package scrape

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	. "github.com/xbapps/xbvr/pkg/otel"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
	"strings"

	"github.com/gocolly/colly/v2"
	"github.com/mozillazg/go-slugify"
	"github.com/thoas/go-funk"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
)

func VirtualRealPornSite(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, scraperID string, siteID string, URL string, singeScrapeAdditionalInfo string, limitScraping bool) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.VirtualRealPornSite")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	defer wg.Done()
	logScrapeStart(ctx, scraperID, siteID)
	page := 1

	imageCollector := createCollector(ctx, "virtualrealporn.com", "virtualrealtrans.com", "virtualrealgay.com", "virtualrealpassion.com", "virtualrealamateurporn.com", "static.virtualrealhub.com")
	sceneCollector := createCollector(ctx, "virtualrealporn.com", "virtualrealtrans.com", "virtualrealgay.com", "virtualrealpassion.com", "virtualrealamateurporn.com")
	siteCollector := createCollector(ctx, "virtualrealporn.com", "virtualrealtrans.com", "virtualrealgay.com", "virtualrealpassion.com", "virtualrealamateurporn.com")

	imageCollector.OnResponse(func(r *colly.Response) {
		if _, _, err := image.Decode(bytes.NewReader(r.Body)); err == nil {
			r.Ctx.Put("valid", "1")
		}
	})

	sceneCollector.OnHTML(`html`, func(e *colly.HTMLElement) {
		sc := models.ScrapedScene{}
		sc.ScraperID = scraperID
		sc.SceneType = "VR"
		sc.Studio = "VirtualRealPorn"
		sc.Site = siteID
		sc.HomepageURL = strings.Split(e.Request.URL.String(), "?")[0]

		// Scene ID - from the player element used by the redesigned site.
		e.ForEach(`dl8-video`, func(id int, e *colly.HTMLElement) {
			if id == 0 {
				sc.SiteID = e.Attr("data-video-id")
				sc.SceneID = slugify.Slugify(sc.Site) + "-" + sc.SiteID
			}
		})

		// Title
		e.ForEach(`title`, func(id int, e *colly.HTMLElement) {
			sc.Title = strings.TrimSpace(strings.Split(e.Text, "|")[0])
			sc.Title = strings.TrimSpace(strings.Replace(sc.Title, "▷ ", "", -1))
		})

		// Cover URLs
		e.ForEach(`meta[property="og:image"]`, func(id int, e *colly.HTMLElement) {
			if len(sc.Covers) == 0 {
				u := strings.Split(e.Request.AbsoluteURL(e.Attr("content")), "?")[0]
				ctx := colly.NewContext()
				if err := imageCollector.Request("GET", u, nil, ctx, nil); err == nil {
					if ctx.Get("valid") != "" {
						sc.Covers = append(sc.Covers, u)
					}
				}
			}
		})

		// Gallery
		e.ForEach(`a.vd-screenshots__item`, func(id int, e *colly.HTMLElement) {
			u := e.Attr("href")
			if u == "" {
				u = e.Attr("data-gallery-src")
			}
			u = e.Request.AbsoluteURL(strings.Split(u, "?")[0])
			if u != "" {
				sc.Gallery = append(sc.Gallery, u)
			}
		})

		// Tags
		e.ForEach(`a.vd-tags__tag`, func(id int, e *colly.HTMLElement) {
			sc.Tags = append(sc.Tags, strings.TrimSpace(e.Text))
		})
		if scraperID == "virtualrealgay" {
			sc.Tags = append(sc.Tags, "Gay")
		}

		// Cast
		sc.ActorDetails = make(map[string]models.ActorDetails)
		e.ForEach(`div.vd-pornstar`, func(id int, e *colly.HTMLElement) {
			name := strings.TrimSpace(e.DOM.Find("span.vd-pornstar__name").Text())
			name = strings.TrimSpace(strings.TrimSuffix(name, " VR"))
			profileURL := e.Request.AbsoluteURL(e.DOM.Find("a.vd-pornstar__link").AttrOr("href", ""))
			if name != "" {
				sc.Cast = append(sc.Cast, name)
				sc.ActorDetails[name] = models.ActorDetails{Source: scraperID + " scrape", ProfileUrl: profileURL}
			}
		})

		// Duration / release date / synopsis from JSON-LD VideoObject.
		e.ForEach(`script[type='application/ld+json']`, func(id int, e *colly.HTMLElement) {
			var jsonResult map[string]interface{}
			if err := json.Unmarshal([]byte(e.Text), &jsonResult); err != nil || jsonResult["@type"] != "VideoObject" {
				return
			}

			if duration, ok := jsonResult["duration"].(string); ok {
				duration = strings.TrimSuffix(strings.TrimPrefix(duration, "PT"), "S")
				if seconds, err := strconv.Atoi(duration); err == nil {
					sc.Duration = seconds / 60
				}
			}
			if uploaded, ok := jsonResult["uploadDate"].(string); ok && len(uploaded) >= 10 {
				sc.Released = uploaded[:10]
			}
			if description, ok := jsonResult["description"].(string); ok {
				sc.Synopsis = description
			}
		})

		urlParts := strings.Split(strings.TrimSuffix(sc.HomepageURL, "/"), "/")
		fpName := urlParts[len(urlParts)-1]
		if fpName != "" {
			siteIDAcronym := "VRP"
			switch siteID {
			case "VirtualRealTrans":
				siteIDAcronym = "VRT"
			case "VirtualRealAmateurPorn":
				siteIDAcronym = "VRAM"
			case "VirtualRealGay":
				siteIDAcronym = "VRG"
			case "VirtualRealPassion":
				siteIDAcronym = "VRPA"
			}
			sc.Filenames = virtualRealFilenames(siteID, siteIDAcronym, fpName)
		}

		params := models.TrailerScrape{SceneUrl: sc.HomepageURL, HtmlElement: "dl8-video source", ContentPath: "src", QualityPath: "quality", ContentBaseUrl: URL}
		strParams, _ := json.Marshal(params)
		sc.TrailerType = "scrape_html"
		sc.TrailerSrc = string(strParams)

		if sc.SceneID != "" {
			out <- sc
		}
	})

	siteCollector.OnHTML(`a.data-title`, func(e *colly.HTMLElement) {
		sceneURL := strings.Split(e.Request.AbsoluteURL(e.Attr("href")), "?")[0]
		if e.Index == 0 && !limitScraping {
			page++
			siteCollector.Visit(fmt.Sprintf("%svideos/?page=%v", URL, page))
		}
		if !funk.ContainsString(knownScenes, sceneURL) {
			sceneCollector.Visit(sceneURL)
		}
	})

	if singleSceneURL != "" {
		sceneCollector.Visit(singleSceneURL)
	} else {
		siteCollector.Visit(fmt.Sprintf("%svideos/?page=%v", URL, page))
	}

	if updateSite {
		updateSiteLastUpdate(ctx, scraperID)
	}
	logScrapeFinished(ctx, scraperID, siteID)
	return nil
}

func virtualRealFilenames(siteID string, acronym string, fpName string) []string {
	return []string{
		acronym + "_" + fpName + "_Trailer_PS4_180_sbs.mp4",
		siteID + "_" + fpName + "_3K_180_sbs.mp4",
		acronym + "_" + fpName + "_180_sbs.mp4",
		siteID + ".com_-_" + fpName + "_-_180_sbs.mp4",
		siteID + "_" + fpName + "_4096x2040_180_sbs.mp4",
		acronym + "_" + fpName + "_Pro_180_sbs.mp4",
		siteID + ".com_-_" + fpName + "_-_Pro_180_sbs.mp4",
		siteID + ".com_-_" + fpName + "_-_Trailer.mp4",
		siteID + "_" + fpName + "_4864_180x180_3dh.mp4",
		siteID + "_-_" + fpName + "_-_h264P_180x180_3dh.mp4",
		siteID + "_" + fpName + "_4K_30M_180x180_3dh.mp4",
		siteID + "_" + fpName + "_4K_h265_180x180_3dh.mp4",
		siteID + "_-_" + fpName + "_-_vp9_180x180_3dh.mp4",
		siteID + "_-_" + fpName + "_-_180x180_3dh.mp4",
		siteID + "_-_" + fpName + "_-_Trailer_Streaming_3dh.mp4",
		siteID + "_" + fpName + "_4K_180x180_3dh.mp4",
		siteID + ".com_-_" + fpName + "_-_Trailer_-_Smartphone.mp4",
		siteID + "_" + fpName + "_1920_180x180_3dh.mp4",
		siteID + ".com_-_" + fpName + "_-_1920.mp4",
		siteID + "_" + fpName + "_8K_180x180_3dh.mp4",
		siteID + "_" + fpName + "_5K_30M_180x180_3dh.mp4",
		siteID + "_" + fpName + "_5K_180x180_3dh.mp4",
		siteID + "_-_" + fpName + "_-_5K_180x180_3dh.mp4",
		siteID + ".com_-_" + fpName + "_-_5K_180x180_3dh.mp4",
		siteID + ".com_-_" + fpName + "_-_h264.mp4",
	}
}

func VirtualRealPorn(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.VirtualRealPorn")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return VirtualRealPornSite(ctx, wg, updateSite, knownScenes, out, singleSceneURL, "virtualrealporn", "VirtualRealPorn", "https://virtualrealporn.com/", singeScrapeAdditionalInfo, limitScraping)
}
func VirtualRealTrans(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.VirtualRealTrans")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return VirtualRealPornSite(ctx, wg, updateSite, knownScenes, out, singleSceneURL, "virtualrealtrans", "VirtualRealTrans", "https://virtualrealtrans.com/", singeScrapeAdditionalInfo, limitScraping)
}
func VirtualRealAmateur(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.VirtualRealAmateur")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return VirtualRealPornSite(ctx, wg, updateSite, knownScenes, out, singleSceneURL, "virtualrealamateur", "VirtualRealAmateurPorn", "https://virtualrealamateurporn.com/", singeScrapeAdditionalInfo, limitScraping)
}
func VirtualRealGay(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.VirtualRealGay")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return VirtualRealPornSite(ctx, wg, updateSite, knownScenes, out, singleSceneURL, "virtualrealgay", "VirtualRealGay", "https://virtualrealgay.com/", singeScrapeAdditionalInfo, limitScraping)
}
func VirtualRealPassion(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.VirtualRealPassion")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return VirtualRealPornSite(ctx, wg, updateSite, knownScenes, out, singleSceneURL, "virtualrealpassion", "VirtualRealPassion", "https://virtualrealpassion.com/", singeScrapeAdditionalInfo, limitScraping)
}

func init() {
	registerScraper("virtualrealporn", "VirtualRealPorn", "https://pbs.twimg.com/profile_images/921297545195859968/E5-ClWkm_200x200.jpg", "virtualrealporn.com", VirtualRealPorn)
	registerScraper("virtualrealtrans", "VirtualRealTrans", "https://pbs.twimg.com/profile_images/921298616970555392/3coTQ6UZ_200x200.jpg", "virtualrealtrans.com", VirtualRealTrans)
	registerScraper("virtualrealgay", "VirtualRealGay", "https://pbs.twimg.com/profile_images/921298132129992704/jIOE0LxX_200x200.jpg", "virtualrealgay.com", VirtualRealGay)
	registerScraper("virtualrealpassion", "VirtualRealPassion", "https://pbs.twimg.com/profile_images/921298874249175041/LjWabMPh_200x200.jpg", "virtualrealpassion.com", VirtualRealPassion)
	registerScraper("virtualrealamateur", "VirtualRealAmateurPorn", "https://mcdn.vrporn.com/files/20170718094205/virtualrealameteur-vr-porn-studio-vrporn.com-virtual-reality.png", "virtualrealamateurporn.com", VirtualRealAmateur)
}
