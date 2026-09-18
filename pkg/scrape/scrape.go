package scrape

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/gocolly/colly/v2"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/net/html"
	"golang.org/x/net/publicsuffix"
)

// The previous exact Chrome 73 fingerprint is blocklisted by some scraper
// targets, including RealJamVR and PornCornVR.
var UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"

// ScraperHTTPClient is a shared client with a sane timeout for plain-HTTP
// scraper requests (previously several scrapers used timeout-less clients).
// The SSRF-safe transport re-validates redirect targets.
var ScraperHTTPClient = &http.Client{Timeout: 60 * time.Second, Transport: common.SSRFSafeTransport{}}

func createCollector(ctx context.Context, domains ...string) *colly.Collector {
	ctx, span := XBVRTrace.Start(ctx, "scrape.createCollector")
	defer span.End()
	c := colly.NewCollector(
		colly.AllowedDomains(domains...),
		colly.CacheDir(getScrapeCacheDir(ctx)),
		colly.UserAgent(UserAgent),
	)
	// Route all collector traffic through the SSRF-safe transport, which
	// re-validates every request target — including redirect hops — against
	// ValidateOutboundURL, closing the validate-then-fetch gap (DNS rebinding,
	// 302 to private/loopback) that a one-time URL check leaves open.
	//
	// The proxy (if configured) is applied to the base transport directly:
	// colly's SetProxy/SetProxyFunc would REPLACE any non-*http.Transport
	// transport (i.e. silently drop the SSRF wrapper) — and wrapping after
	// SetProxy would drop the proxy. Clone() shares the collector backend, so
	// this covers cloneCollector users too.
	base := http.DefaultTransport.(*http.Transport).Clone()
	if config.Config.Advanced.ScraperProxy != "" {
		proxyURL, err := url.Parse(config.Config.Advanced.ScraperProxy)
		if err != nil {
			slog.WarnContext(ctx, "Ignoring invalid scraper proxy", "proxy", config.Config.Advanced.ScraperProxy, "error", err)
		} else {
			slog.InfoContext(ctx, "Using proxy for scraping", "proxy", config.Config.Advanced.ScraperProxy)
			base.Proxy = http.ProxyURL(proxyURL)
			base.DisableKeepAlives = true
		}
	}
	c.WithTransport(common.SSRFSafeTransport{Base: base})

	// Set error handler
	c.OnError(func(r *colly.Response, err error) {
		slog.WarnContext(ctx, "Error visiting", "url", r.Request.URL, "error", err)
	})

	c = createCallbacks(ctx, c)

	// see if the domain has a limit and set it
	for _, domain := range domains {
		SetupCollector(ctx, GetCoreDomain(ctx, domain)+"-scraper", c)
		slog.DebugContext(ctx, "Using Header/Cookies from scraper config", "config", GetCoreDomain(ctx, domain)+"-scraper")
		if Limiters == nil {
			LoadScraperRateLimits(ctx)
		}
		limiter := GetRateLimiter(ctx, domain)
		if limiter != nil {
			randomdelay := limiter.maxDelay - limiter.minDelay
			delay := limiter.minDelay
			c.Limit(&colly.LimitRule{
				DomainGlob:  "*",
				Delay:       delay,       // Delay between requests to domains matching the glob
				RandomDelay: randomdelay, // Max additional random delay added to the delay
			})
			break
		}
	}

	return c
}

func cloneCollector(ctx context.Context, c *colly.Collector) *colly.Collector {
	ctx, span := XBVRTrace.Start(ctx, "scrape.cloneCollector")
	defer span.End()
	x := c.Clone()
	x = createCallbacks(ctx, x)
	return x
}

func createCallbacks(ctx context.Context, c *colly.Collector) *colly.Collector {
	ctx, span := XBVRTrace.Start(ctx, "scrape.createCallbacks")
	defer span.End()
	const maxRetries = 15

	c.OnRequest(func(r *colly.Request) {
		attempt := r.Ctx.GetAny("attempt")

		if attempt == nil {
			r.Ctx.Put("attempt", 1)
		}

		slog.InfoContext(ctx, "visiting", "url", r.URL.String())
	})

	c.OnError(func(r *colly.Response, err error) {
		attempt := r.Ctx.GetAny("attempt").(int)

		if r.StatusCode == 429 {
			slog.ErrorContext(ctx, "HTTP 429", "status", r.StatusCode, "error", err)

			if attempt <= maxRetries {
				unCache(ctx, r.Request.URL.String(), c.CacheDir)
				slog.ErrorContext(ctx, "Waiting 2 seconds before next request...")
				r.Ctx.Put("attempt", attempt+1)
				time.Sleep(2 * time.Second)
				r.Request.Retry()
			}
		}
	})

	return c
}

func DeleteScrapeCache(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.DeleteScrapeCache")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return os.RemoveAll(getScrapeCacheDir(ctx))
}

func getScrapeCacheDir(ctx context.Context) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getScrapeCacheDir")
	defer span.End()
	return common.ScrapeCacheDir
}

func registerScraper(id string, name string, avatarURL string, domain string, f models.ScraperFunc) {
	models.RegisterScraper(id, name, avatarURL, domain, f, "")
}

func registerAlternateScraper(id string, name string, avatarURL string, domain string, masterSiteId string, f models.ScraperFunc) {
	// alternate scrapers are to scrape scenes available at other sites to match against a scenes from the studio's site, eg scrape VRHush scenes from SLR and match to scenes from VRHush
	models.RegisterScraper(id, name, avatarURL, domain, f, masterSiteId)
}

func logScrapeStart(ctx context.Context, id string, name string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.logScrapeStart")
	defer span.End()
	slog.InfoContext(ctx, "Starting "+name+" scraper", "task", "scraperProgress", "scraperID", id, "progress", 0, "started", true, "completed", false)
	common.MarkScraperRunning(id)
	common.RecordScrapeMessage("Scraping " + name)
}

func logScrapeFinished(ctx context.Context, id string, name string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.logScrapeFinished")
	defer span.End()
	slog.InfoContext(ctx, "Finished "+name+" scraper", "task", "scraperProgress", "scraperID", id, "progress", 0, "started", false, "completed", true)
	common.MarkScraperDone(id)
	common.RecordScrapeMessage("Finished " + name)
}

func unCache(ctx context.Context, URL string, cacheDir string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.unCache")
	defer span.End()
	sum := sha1.Sum([]byte(URL))
	hash := hex.EncodeToString(sum[:])
	dir := path.Join(cacheDir, hash[:2])
	filename := path.Join(dir, hash)
	if err := os.Remove(filename); err != nil && !os.IsNotExist(err) {
		// a missing cache file is expected (e.g. after a 429); never fatal
		slog.ErrorContext(ctx, "Failed to remove scrape cache file", "error", err)
	}
}

func updateSiteLastUpdate(ctx context.Context, id string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.updateSiteLastUpdate")
	defer span.End()
	var site models.Site
	err := site.GetIfExist(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load site", "error", err)
		return
	}
	site.LastUpdate = time.Now()
	site.Save(ctx)
}

func traverseNodes(ctx context.Context, node *html.Node, fn func(*html.Node)) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.traverseNodes")
	defer span.End()
	if node == nil {
		return
	}

	fn(node)

	for cur := node.FirstChild; cur != nil; cur = cur.NextSibling {
		traverseNodes(ctx, cur, fn)
	}
}

func findComments(ctx context.Context, sel *goquery.Selection) []string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.findComments")
	defer span.End()
	comments := []string{}
	for _, node := range sel.Nodes {
		traverseNodes(ctx, node, func(node *html.Node) {
			if node.Type == html.CommentNode {
				comments = append(comments, node.Data)
			}
		})
	}
	return comments
}

func getFilenameFromURL(ctx context.Context, u string) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getFilenameFromURL")
	defer span.End()
	p, _ := url.Parse(u)
	return path.Base(p.Path)
}

func getTextFromHTMLWithSelector(ctx context.Context, data string, sel string) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getTextFromHTMLWithSelector")
	defer span.End()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(data))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse HTML document", "error", err)
		return ""
	}
	return strings.TrimSpace(doc.Find(sel).Text())
}
func CreateCollector(ctx context.Context, domains ...string) *colly.Collector {
	ctx, span := XBVRTrace.Start(ctx, "scrape.CreateCollector")
	defer span.End()
	return createCollector(ctx, domains...)
}

func GetCoreDomain(ctx context.Context, domain string) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetCoreDomain")
	defer span.End()
	if strings.HasPrefix(domain, "http") {
		if parsedURL, err := url.Parse(domain); err == nil {
			domain = parsedURL.Hostname()
		}
	}
	domain = strings.TrimPrefix(domain, "www.")
	// use the public suffix list so multi-part TLDs work
	// (previously "example.co.uk" became "example.co")
	if eTLDPlusOne, err := publicsuffix.EffectiveTLDPlusOne(domain); err == nil {
		if suffix, _ := publicsuffix.PublicSuffix(eTLDPlusOne); suffix != "" {
			return strings.TrimSuffix(eTLDPlusOne, "."+suffix)
		}
	}
	// fallback for unlisted/invalid domains: previous heuristic
	parts := strings.Split(domain, ".")
	if len(parts) > 1 {
		return strings.Join(parts[:len(parts)-1], ".")
	}
	return domain
}
