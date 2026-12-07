package config

import (
	"errors"
	"os"
	"strings"
)

type Config struct {
	Address, DBType, DBDSN, RedisURL, Secret, AdminUsername, AdminPassword string
	CookieSecure                                                           bool
	DevMode                                                                bool
	// TrustedProxies 决定采信哪些来源的 X-Forwarded-For；为空时用本机回环 + Docker 私有网段。
	TrustedProxies []string
	// 在线升级：版本/镜像由构建注入，Watchtower 地址与令牌由部署注入（留空则禁用升级按钮）。
	Version         string
	Image           string
	WatchtowerURL   string
	WatchtowerToken string
}

func Load() (Config, error) {
	c := Config{Address: value("LISTEN_ADDR", ":8080"), DBType: value("DB_TYPE", "sqlite"), DBDSN: value("DB_DSN", "./data.db"), RedisURL: os.Getenv("REDIS_URL"), Secret: os.Getenv("APP_SECRET_KEY"), AdminUsername: os.Getenv("ADMIN_USERNAME"), AdminPassword: os.Getenv("ADMIN_PASSWORD"), CookieSecure: os.Getenv("COOKIE_SECURE") == "true"}
	c.DevMode = os.Getenv("DEV_MODE") == "true"
	c.Version = value("APP_VERSION", "dev")
	c.Image = os.Getenv("IMAGE_TAG")
	c.WatchtowerURL = strings.TrimRight(os.Getenv("WATCHTOWER_API_URL"), "/")
	c.WatchtowerToken = os.Getenv("WATCHTOWER_API_TOKEN")
	for _, v := range strings.Split(os.Getenv("TRUSTED_PROXIES"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			c.TrustedProxies = append(c.TrustedProxies, v)
		}
	}
	if len(c.Secret) < 32 {
		return c, errors.New("APP_SECRET_KEY 至少需要 32 字节")
	}
	if c.DBType != "sqlite" && c.DBType != "postgres" {
		return c, errors.New("DB_TYPE 仅支持 sqlite 或 postgres")
	}
	return c, nil
}

func value(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
