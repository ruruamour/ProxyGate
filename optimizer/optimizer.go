package optimizer

import (
	"context"
	"log"
	"math/rand"
	"time"

	"proxygate/config"
	"proxygate/fetcher"
	"proxygate/pool"
	"proxygate/storage"
	"proxygate/validator"
)

const (
	optimizeCandidateBudget    = 256
	optimizeMaxReplacements    = 10
	optimizeMaxHTTPConcurrency = 64
)

// Optimizer 优化轮换器
type Optimizer struct {
	storage   *storage.Storage
	fetcher   *fetcher.Fetcher
	validator *validator.Validator
	poolMgr   *pool.Manager
	cfg       *config.Config
}

func NewOptimizer(s *storage.Storage, f *fetcher.Fetcher, v *validator.Validator, pm *pool.Manager, cfg *config.Config) *Optimizer {
	return &Optimizer{
		storage:   s,
		fetcher:   f,
		validator: v,
		poolMgr:   pm,
		cfg:       cfg,
	}
}

func (o *Optimizer) currentConfig() *config.Config {
	if cfg := config.Get(); cfg != nil {
		return cfg
	}
	return o.cfg
}

func selectOptimizeCandidates(candidates []storage.Proxy, needHTTP, needSOCKS5 bool, budget int) []storage.Proxy {
	if len(candidates) == 0 || (!needHTTP && !needSOCKS5) || budget <= 0 {
		return nil
	}

	filtered := make([]storage.Proxy, 0, len(candidates))
	for _, c := range candidates {
		if c.Protocol == "http" && !needHTTP {
			continue
		}
		if c.Protocol == "socks5" && !needSOCKS5 {
			continue
		}
		if c.Protocol != "http" && c.Protocol != "socks5" {
			continue
		}
		filtered = append(filtered, c)
	}
	if len(filtered) <= budget {
		return filtered
	}

	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	rng.Shuffle(len(filtered), func(i, j int) {
		filtered[i], filtered[j] = filtered[j], filtered[i]
	})
	return filtered[:budget]
}

// RunOnce 执行一次优化轮换
func (o *Optimizer) RunOnce() {
	o.RunOnceContext(context.Background())
}

// RunOnceContext 执行一次支持取消的优化轮换
func (o *Optimizer) RunOnceContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	log.Println("[optimize] 🎯 开始优化轮换...")
	cfg := o.currentConfig()
	if cfg.CustomProxyMode == "custom_only" {
		log.Println("[optimize] custom_only 模式，跳过免费池优化")
		return
	}

	// 获取池子状态
	status, err := o.poolMgr.GetStatus()
	if err != nil {
		log.Printf("[optimize] 获取状态失败: %v", err)
		return
	}

	// 只有健康状态才执行优化
	if status.State != "healthy" {
		log.Printf("[optimize] 池子状态 %s，跳过优化", status.State)
		return
	}

	// 先检查是否真的存在可替换的慢代理，避免全 S 级池子白抓公网代理
	httpWorst, _ := o.storage.GetWorstProxies("http", 1)
	socks5Worst, _ := o.storage.GetWorstProxies("socks5", 1)
	needHTTP := len(httpWorst) > 0
	needSOCKS5 := len(socks5Worst) > 0
	if !needHTTP && !needSOCKS5 {
		log.Println("[optimize] 当前无可替换的慢代理，跳过本轮抓取")
		return
	}

	preferredProtocol := ""
	switch {
	case needHTTP && !needSOCKS5:
		preferredProtocol = "http"
	case !needHTTP && needSOCKS5:
		preferredProtocol = "socks5"
	}

	// 抓取新的候选代理（优化模式）
	log.Printf("[optimize] 抓取新候选代理（协议偏好=%s）...", preferredProtocol)
	candidates, err := o.fetcher.FetchSmart("optimize", preferredProtocol)
	if err != nil {
		log.Printf("[optimize] 抓取失败: %v", err)
		return
	}

	sampled := selectOptimizeCandidates(candidates, needHTTP, needSOCKS5, optimizeCandidateBudget)
	if len(sampled) == 0 {
		log.Println("[optimize] 无匹配协议候选，跳过优化")
		return
	}
	log.Printf("[optimize] 抓取到 %d 个候选代理，本轮抽样验证 %d 个", len(candidates), len(sampled))

	concurrency := cfg.OptimizeConcurrency
	if concurrency <= 0 {
		concurrency = 50
	}
	if needHTTP && concurrency > optimizeMaxHTTPConcurrency {
		concurrency = optimizeMaxHTTPConcurrency
	}
	validate := validator.New(concurrency, cfg.ValidateTimeout, cfg.ValidateURL)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	validCount := 0
	replacedCount := 0
	for result := range validate.ValidateStreamContext(runCtx, sampled) {
		if !result.Valid {
			continue
		}
		latencyMs := int(result.Latency.Milliseconds())
		if latencyMs > cfg.MaxLatencyHealthy {
			continue
		}
		validCount++

		exitIP := result.ExitIP
		if exitIP == "" {
			exitIP = "UNKNOWN"
		}
		exitLocation := result.ExitLocation
		if exitLocation == "" {
			exitLocation = "UNKNOWN"
		}

		added, reason := o.poolMgr.TryAddProxy(storage.Proxy{
			Address:      result.Proxy.Address,
			Protocol:     result.Proxy.Protocol,
			ExitIP:       exitIP,
			ExitLocation: exitLocation,
			Latency:      latencyMs,
		})
		if added && reason == "replaced" {
			replacedCount++
			if replacedCount >= optimizeMaxReplacements {
				log.Printf("[optimize] 已替换 %d 个代理，提前结束本轮优化", replacedCount)
				cancel()
			}
		}
	}

	elapsed := time.Since(start)
	log.Printf("[optimize] ✅ 完成: 抽样%d 优质%d 替换%d 耗时%v",
		len(sampled), validCount, replacedCount, elapsed)
}

// StartBackground 后台定时优化
func (o *Optimizer) StartBackground(ctx context.Context) {
	go func() {
		for {
			cfg := o.currentConfig()
			interval := time.Duration(cfg.OptimizeInterval) * time.Minute
			if interval <= 0 {
				interval = 30 * time.Minute
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				o.RunOnceContext(ctx)
			}
		}
	}()
	log.Printf("[optimize] 优化轮换器已启动，间隔 %d 分钟", o.currentConfig().OptimizeInterval)
}
