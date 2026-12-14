// Package config 负责加载和解析 YAML 配置文件。
package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

const DefaultDynamicFeedLimit = 200

const (
	// DefaultStartupDelay 是后台刷新启动前的默认等待秒数。
	DefaultStartupDelay = 5
	// DefaultMaxRetries 是后台刷新一次 feed 的默认最大尝试次数。
	DefaultMaxRetries = 3
	// DefaultRetryBaseDelay 是后台刷新指数退避的默认基础秒数。
	DefaultRetryBaseDelay = 5
)

// Config 是 RSSGen 的顶层配置结构。
type Config struct {
	Server    ServerConfig           `yaml:"server"`
	Cache     CacheConfig            `yaml:"cache"`
	Scraper   ScraperConfig          `yaml:"scraper"`
	Refresher RefresherConfig        `yaml:"refresher"`
	Notifier  NotifierConfig         `yaml:"notifier"`
	Routes    map[string]RouteConfig `yaml:"routes"`
	Media     *MediaConfig           `yaml:"media"`
	Backfill  BackfillConfig         `yaml:"backfill"`
}

// BackfillConfig 是仅供 backfill 命令使用的配置；server 不读取，由 backfill 入口校验。
type BackfillConfig struct {
	MinifluxURL      string `yaml:"miniflux_url"`
	MinifluxAPIToken string `yaml:"miniflux_api_token"`
	ImmichURL        string `yaml:"immich_url"`
}

// MediaConfig 是可选的图片归档配置。
type MediaConfig struct {
	Immich       ImmichConfig `yaml:"immich"`
	AllowedHosts []string     `yaml:"allowed_hosts"`
	MaxSizeMB    int          `yaml:"max_size_mb"`
}

// ImmichConfig 指定归档相册及访问凭据。
type ImmichConfig struct {
	URL string `yaml:"url"`
	// APIURL 覆盖调用 Immich API 的地址，不来自 media 段；backfill 用 backfill.immich_url 填充。
	// 写进正文的地址始终是 URL。
	APIURL   string `yaml:"-"`
	APIKey   string `yaml:"api_key"`
	AlbumID  string `yaml:"album_id"`
	ShareKey string `yaml:"share_key"`
}

// ServerConfig 是 HTTP 服务器配置。
type ServerConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

// CacheConfig 是缓存 TTL 配置。
type CacheConfig struct {
	FeedTTL int `yaml:"feed_ttl"`
}

// ScraperConfig 是反爬全局配置。
type ScraperConfig struct {
	Proxy       string  `yaml:"proxy"`
	RateLimit   float64 `yaml:"rate_limit"`
	Impersonate string  `yaml:"impersonate"`
}

// RefresherConfig 是后台刷新器配置。
type RefresherConfig struct {
	StartupDelay     int    `yaml:"startup_delay"`
	MaxRetries       int    `yaml:"max_retries"`
	RetryBaseDelay   int    `yaml:"retry_base_delay"`
	PreinitURL       string `yaml:"preinit_url"`
	DynamicFeedLimit *int   `yaml:"dynamic_feed_limit"`
}

// NotifierConfig 是通知配置。
type NotifierConfig struct {
	Enabled            bool     `yaml:"enabled"`
	ServiceURLs        []string `yaml:"service_urls"`         // shoutrrr 通知 URL 列表
	BusinessErrorCodes []int    `yaml:"business_error_codes"` // 自定义业务错误码，为空时使用默认值
}

// RouteConfig 是单个路由的配置（通用字段，各路由可自行扩展）。
type RouteConfig struct {
	Enabled                bool         `yaml:"enabled"`
	Cookie                 string       `yaml:"cookie"`
	RateLimit              *float64     `yaml:"rate_limit,omitempty"`
	Proxy                  *string      `yaml:"proxy,omitempty"`
	Impersonate            *string      `yaml:"impersonate,omitempty"`
	PreheatOnStartup       bool         `yaml:"preheat_on_startup"`
	RefreshInterval        int          `yaml:"refresh_interval"`
	RefreshJitter          int          `yaml:"refresh_jitter"`
	Feeds                  []FeedConfig `yaml:"feeds"`
	DefaultInclude         []string     `yaml:"default_include,omitempty"`
	IncludeSelfInteraction *bool        `yaml:"include_self_interaction,omitempty"`
}

// FeedInclude 优先使用匹配 feed 的非空类别列表，其次使用路由默认类别，都未配置时返回 nil。
func (rc RouteConfig) FeedInclude(feedID string) []string {
	if feedID != "" {
		for _, fc := range rc.Feeds {
			if fc.UserID == feedID && len(fc.Include) > 0 {
				return fc.Include
			}
		}
	}
	if len(rc.DefaultInclude) > 0 {
		return rc.DefaultInclude
	}
	return nil
}

// NeedsScheduling 判断路由是否需要后台调度（启动预热或定时刷新）。
func (rc RouteConfig) NeedsScheduling() bool {
	return rc.Enabled && (rc.PreheatOnStartup || rc.RefreshInterval > 0)
}

// FeedConfig 是路由中单个 feed 的配置。
type FeedConfig struct {
	UserID  string   `yaml:"user_id"`
	Alias   string   `yaml:"alias"`
	Include []string `yaml:"include,omitempty"`
}

// ResolvedRouteConfig 是合并全局 scraper 配置与路由级覆盖后、传给路由的最终配置。
// 路由直接读取强类型字段，不再做 map 类型断言。
type ResolvedRouteConfig struct {
	Cookie                 string
	RateLimit              float64
	Proxy                  string
	Impersonate            string
	DefaultInclude         []string
	IncludeSelfInteraction bool
	Feeds                  []FeedConfig
}

// ResolveRoute 将全局 scraper 配置作为默认值，叠加路由级覆盖，产出传给路由的最终配置。
// 同步请求与后台刷新共用此函数，确保两条路径行为一致（全局 proxy/impersonate 不再丢失）。
func ResolveRoute(global ScraperConfig, rc RouteConfig) ResolvedRouteConfig {
	out := ResolvedRouteConfig{
		Cookie:         rc.Cookie,
		RateLimit:      global.RateLimit,
		Proxy:          global.Proxy,
		Impersonate:    global.Impersonate,
		DefaultInclude: rc.DefaultInclude,
		Feeds:          rc.Feeds,
	}
	if rc.RateLimit != nil {
		out.RateLimit = *rc.RateLimit
	}
	if rc.Proxy != nil {
		out.Proxy = *rc.Proxy
	}
	if rc.Impersonate != nil {
		out.Impersonate = *rc.Impersonate
	}
	if rc.IncludeSelfInteraction != nil {
		out.IncludeSelfInteraction = *rc.IncludeSelfInteraction
	}
	return out
}

// Load 从指定路径加载 YAML 配置文件并返回 Config 结构体。
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 %s: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件 %s: %w", path, err)
	}

	// 设置默认值
	setDefaults(&cfg)
	if cfg.Media != nil {
		if err := validateMedia(cfg.Media); err != nil {
			return nil, err
		}
	}

	return &cfg, nil
}

func setDefaults(cfg *Config) {
	if cfg.Media != nil && cfg.Media.MaxSizeMB == 0 {
		cfg.Media.MaxSizeMB = 20
	}
	if cfg.Server.Host == "" {
		cfg.Server.Host = "0.0.0.0"
	}
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 8000
	}
	if cfg.Cache.FeedTTL == 0 {
		cfg.Cache.FeedTTL = 21600
	}
	if cfg.Scraper.RateLimit == 0 {
		cfg.Scraper.RateLimit = 1.0
	}
	if cfg.Scraper.Impersonate == "" {
		cfg.Scraper.Impersonate = "chrome_131"
	}
	if cfg.Refresher.StartupDelay == 0 {
		cfg.Refresher.StartupDelay = DefaultStartupDelay
	}
	if cfg.Refresher.MaxRetries == 0 {
		cfg.Refresher.MaxRetries = DefaultMaxRetries
	}
	if cfg.Refresher.RetryBaseDelay == 0 {
		cfg.Refresher.RetryBaseDelay = DefaultRetryBaseDelay
	}
}

func validateMedia(cfg *MediaConfig) error {
	for _, field := range []struct{ name, value string }{
		{"url", cfg.Immich.URL}, {"api_key", cfg.Immich.APIKey},
		{"album_id", cfg.Immich.AlbumID}, {"share_key", cfg.Immich.ShareKey},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("media.immich.%s 不能为空", field.name)
		}
	}
	u, err := url.Parse(cfg.Immich.URL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return fmt.Errorf("media.immich.url 必须是包含协议和主机的绝对 URL")
	}
	cfg.Immich.URL = strings.TrimRight(cfg.Immich.URL, "/")
	if cfg.MaxSizeMB < 1 {
		return fmt.Errorf("media.max_size_mb 必须为正数")
	}
	if len(cfg.AllowedHosts) == 0 {
		return fmt.Errorf("media.allowed_hosts 不能为空")
	}
	for _, host := range cfg.AllowedHosts {
		name := strings.TrimPrefix(host, "*.")
		if name == "" || strings.ContainsAny(name, "*/:@?# ") {
			return fmt.Errorf("media.allowed_hosts 必须为主机名或 *. 前缀通配主机名")
		}
	}
	return nil
}
