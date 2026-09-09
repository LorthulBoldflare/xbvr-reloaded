package scrape

import (
	"context"
	"encoding/json"
	. "github.com/xbapps/xbvr/pkg/otel"
	"io"
	"net/http"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/gocolly/colly/v2"
	"github.com/xbapps/xbvr/pkg/models"
	"gorm.io/gorm"
)

type ScrapeHttpKeyValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
type ScrapeHttpCookieDetail struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
	Path   string `json:"path"`
	Host   string `json:"host"`
}
type ScrapeHttpConfig struct {
	Headers []ScrapeHttpKeyValue     `json:"headers"`
	Cookies []ScrapeHttpCookieDetail `json:"cookies"`
	Body    string                   `json:"body"`
	Other   []ScrapeHttpKeyValue     `json:"other"`
}

type ScrapeHttpKeyAndConfig struct {
	Id     string           `json:"domain_key"`
	Config ScrapeHttpConfig `json:"config"`
}

func SetupHtmlRequest(ctx context.Context, kvKey string, req *http.Request) *http.Request {
	ctx, span := XBVRTrace.Start(ctx, "scrape.SetupHtmlRequest")
	defer span.End()
	conf := GetScrapeHttpConfig(ctx, kvKey)
	for _, header := range conf.Headers {
		req.Header.Add(header.Key, header.Value)
	}
	for _, cookie := range conf.Cookies {
		req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value, Domain: cookie.Domain, Path: cookie.Path})
	}
	if conf.Body != "" {
		body := strings.NewReader(conf.Body)
		req.Body = io.NopCloser(body)
	}
	return req
}
func SetupRestyRequest(ctx context.Context, kvKey string, req *resty.Request) *resty.Request {
	ctx, span := XBVRTrace.Start(ctx, "scrape.SetupRestyRequest")
	defer span.End()
	conf := GetScrapeHttpConfig(ctx, kvKey)
	for _, header := range conf.Headers {
		req.SetHeader(header.Key, header.Value)
	}
	for _, cookie := range conf.Cookies {
		req.SetCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value, Domain: cookie.Domain, Path: cookie.Path})
	}
	if conf.Body != "" {
		body := strings.NewReader(conf.Body)
		req.Body = io.NopCloser(body)
	}
	return req
}
func SetupCollector(ctx context.Context, kvKey string, collector *colly.Collector) *colly.Collector {
	ctx, span := XBVRTrace.Start(ctx, "scrape.SetupCollector")
	defer span.End()
	conf := GetScrapeHttpConfig(ctx, kvKey)
	// setup header for the OnRequest Function
	if len(conf.Headers) > 0 || conf.Body != "" {
		collector.OnRequest(func(r *colly.Request) {
			for _, header := range conf.Headers {
				r.Headers.Set(header.Key, header.Value)
			}
			if conf.Body != "" {
				body := strings.NewReader(conf.Body)
				r.Body = io.NopCloser(body)
			}
		})
	}
	// setup cookies
	for _, cookie := range conf.Cookies {
		c := collector.Cookies(cookie.Host)
		newcookie := http.Cookie{Name: cookie.Name, Value: cookie.Value, Domain: cookie.Domain, Path: cookie.Path}
		c = append(c, &newcookie)
		collector.SetCookies(cookie.Host, c)
	}
	return collector

}
func GetScrapeHttpConfig(ctx context.Context, kvKey string) ScrapeHttpConfig {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetScrapeHttpConfig")
	defer span.End()
	db, _ := models.GetCommonDB(ctx)

	c := ScrapeHttpConfig{}
	var kv models.KV
	kv.Key = kvKey
	kvGot, _ := gorm.G[models.KV](db).Where("`key` = ?", kvKey).First(ctx)
	kv = kvGot
	json.Unmarshal([]byte(kv.Value), &c)
	return c
}

func SaveScrapeHttpConfig(ctx context.Context, kvKey string, config ScrapeHttpConfig) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.SaveScrapeHttpConfig")
	defer span.End()
	var kv models.KV
	kv.Key = kvKey
	jsonStr, _ := json.MarshalIndent(config, "", "  ")
	kv.Value = string(jsonStr)
	kv.Save(ctx)
}

func GetAllScrapeHttpConfigs(ctx context.Context) []ScrapeHttpKeyAndConfig {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetAllScrapeHttpConfigs")
	defer span.End()
	db, _ := models.GetCommonDB(ctx)

	configList := []ScrapeHttpKeyAndConfig{}
	var kvs []models.KV
	kvs, _ = gorm.G[models.KV](db).Where("(`value` like '%headers%' and `value` like '%cookies%') or (`key` like '%-scraper' and `key` like '%-trailers')").Find(ctx)
	for _, kv := range kvs {
		c := ScrapeHttpConfig{}
		json.Unmarshal([]byte(kv.Value), &c)
		configList = append(configList, ScrapeHttpKeyAndConfig{kv.Key, c})
	}
	return configList
}
