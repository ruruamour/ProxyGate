package checker

import (
	"context"
	"log"
	"time"

	"proxygate/config"
	"proxygate/pool"
	"proxygate/storage"
	"proxygate/validator"
)

// HealthChecker 健康检查器
type HealthChecker struct {
	storage   *storage.Storage
	validator *validator.Validator
	cfg       *config.Config
	poolMgr   *pool.Manager
}

func NewHealthChecker(s *storage.Storage, v *validator.Validator, cfg *config.Config, pm *pool.Manager) *HealthChecker {
	return &HealthChecker{
		storage:   s,
		validator: v,
		cfg:       cfg,
		poolMgr:   pm,
	}
}

func (hc *HealthChecker) currentConfig() *config.Config {
	if cfg := config.Get(); cfg != nil {
		return cfg
	}
	return hc.cfg
}

const initialHealthCheckDelay = 15 * time.Second

func sGradeMinCheckAge(cfg *config.Config) time.Duration {
	interval := time.Duration(cfg.HealthCheckInterval) * time.Minute
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	minAge := interval * 6
	if minAge < 15*time.Minute {
		minAge = 15 * time.Minute
	}
	return minAge
}

// RunOnce 执行一次健康检查
func (hc *HealthChecker) RunOnce() {
	hc.RunOnceContext(context.Background())
}

// RunOnceContext 执行一次支持取消的健康检查
func (hc *HealthChecker) RunOnceContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	log.Println("[health] 开始健康检查...")
	cfg := hc.currentConfig()
	validate := validator.New(cfg.HealthCheckConcurrency, cfg.ValidateTimeout, cfg.ValidateURL)
	if cfg.CustomProxyMode == "custom_only" {
		log.Println("[health] custom_only 模式，跳过免费池健康检查")
		return
	}

	// 获取池子状态
	status, err := hc.poolMgr.GetStatus()
	if err != nil {
		log.Printf("[health] 获取状态失败: %v", err)
		return
	}

	batchSize := cfg.HealthCheckBatchSize
	if batchSize <= 0 {
		batchSize = 20
	}

	// 健康状态且S级占比高时，优先检查非S级或有失败记录的代理；若批次未满，再回填超过阈值的陈旧S级代理。
	skipSGrade := status.State == "healthy"
	dist, _ := hc.storage.GetQualityDistribution()
	sGradeCount := dist["S"]
	totalCount := status.Total
	if totalCount > 0 && float64(sGradeCount)/float64(totalCount) > 0.3 {
		skipSGrade = true
	}

	var proxies []storage.Proxy
	staleSCount := 0
	if skipSGrade {
		seen := make(map[string]struct{}, batchSize)
		appendUnique := func(items []storage.Proxy, limit int) int {
			added := 0
			for _, p := range items {
				if len(proxies) >= batchSize || (limit > 0 && added >= limit) {
					break
				}
				if _, ok := seen[p.Address]; ok {
					continue
				}
				seen[p.Address] = struct{}{}
				proxies = append(proxies, p)
				added++
			}
			return added
		}

		// 先为超过阈值的陈旧 S 级代理保留最多一半批次配额，避免非 S 级代理占满批次导致 S 级长期饿死。
		staleQuota := batchSize / 2
		if staleQuota < 1 {
			staleQuota = 1
		}
		staleS, staleErr := hc.storage.GetStaleSGradeForHealthCheck(staleQuota, sGradeMinCheckAge(cfg), "free")
		if staleErr != nil {
			log.Printf("[health] 获取陈旧S级批次失败: %v", staleErr)
		} else {
			staleSCount += appendUnique(staleS, staleQuota)
		}

		remaining := batchSize - len(proxies)
		if remaining > 0 {
			regular, regErr := hc.storage.GetBatchForHealthCheck(remaining, true, "free")
			if regErr != nil {
				log.Printf("[health] 获取检查批次失败: %v", regErr)
				return
			}
			appendUnique(regular, remaining)
		}

		// 若非 S 级代理不足以填满剩余批次，再继续用更多陈旧 S 级补足（按地址去重）。
		if len(proxies) < batchSize && staleSCount == staleQuota {
			extra, extraErr := hc.storage.GetStaleSGradeForHealthCheck(batchSize, sGradeMinCheckAge(cfg), "free")
			if extraErr != nil {
				log.Printf("[health] 补足陈旧S级批次失败: %v", extraErr)
			} else {
				staleSCount += appendUnique(extra, batchSize-len(proxies))
			}
		}
	} else {
		var regErr error
		proxies, regErr = hc.storage.GetBatchForHealthCheck(batchSize, false, "free")
		if regErr != nil {
			log.Printf("[health] 获取检查批次失败: %v", regErr)
			return
		}
	}

	if len(proxies) == 0 {
		log.Println("[health] 无需检查的代理")
		return
	}

	log.Printf("[health] 检查 %d 个免费代理（优先跳过新鲜S级=%v，回填陈旧S级=%d）", len(proxies), skipSGrade, staleSCount)

	maxFailCount := cfg.MaxFailCount
	if maxFailCount <= 0 {
		maxFailCount = 3
	}

	// 执行验证
	validCount := 0
	removeCount := 0
	updateCount := 0

	for result := range validate.ValidateStreamContext(ctx, proxies) {
		if ctx.Err() != nil {
			break
		}
		if result.Valid {
			latencyMs := int(result.Latency.Milliseconds())
			if !cfg.IsLocationAllowed(result.ExitLocation) {
				if result.Proxy.Source == "custom" {
					hc.storage.UpdateExitInfo(result.Proxy.Address, result.ExitIP, result.ExitLocation, latencyMs)
					hc.storage.DisableProxy(result.Proxy.Address)
				} else {
					hc.storage.Delete(result.Proxy.Address)
				}
				removeCount++
				continue
			}

			validCount++
			// 更新延迟和质量等级
			if err := hc.storage.UpdateExitInfo(result.Proxy.Address, result.ExitIP, result.ExitLocation, latencyMs); err == nil {
				updateCount++
			}
		} else {
			// 失败次数+1
			hc.storage.IncrementFailCount(result.Proxy.Address)
			// 如果失败次数 >= maxFailCount
			if result.Proxy.FailCount+1 >= maxFailCount {
				if result.Proxy.Source == "custom" {
					// 订阅代理：禁用而非删除
					hc.storage.DisableProxy(result.Proxy.Address)
				} else {
					hc.storage.Delete(result.Proxy.Address)
				}
				removeCount++
			}
		}
	}

	elapsed := time.Since(start)
	log.Printf("[health] 完成: 验证%d 有效%d 更新%d 移除%d 耗时%v",
		len(proxies), validCount, updateCount, removeCount, elapsed)
}

// StartBackground 后台定时健康检查
func (hc *HealthChecker) StartBackground(ctx context.Context) {
	go func() {
		initialTimer := time.NewTimer(initialHealthCheckDelay)
		select {
		case <-ctx.Done():
			initialTimer.Stop()
			return
		case <-initialTimer.C:
			hc.RunOnceContext(ctx)
		}

		for {
			cfg := hc.currentConfig()
			interval := time.Duration(cfg.HealthCheckInterval) * time.Minute
			if interval <= 0 {
				interval = 5 * time.Minute
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				hc.RunOnceContext(ctx)
			}
		}
	}()
	log.Printf("[health] 健康检查器已启动，间隔 %d 分钟", hc.currentConfig().HealthCheckInterval)
}
