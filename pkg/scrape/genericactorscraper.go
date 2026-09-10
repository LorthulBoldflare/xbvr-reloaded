package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	. "github.com/xbapps/xbvr/pkg/otel"
	"html"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gocolly/colly/v2"
	"github.com/tidwall/gjson"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/externalreference"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
	nethtml "golang.org/x/net/html"
	"gorm.io/gorm"
)

type outputList struct {
	Id       uint
	Url      string
	Linktype string
}

var mutex sync.Mutex
var semaphore chan struct{}

// per-host throttle for actor scraper: serializes concurrent goroutine visits
// to same host with a 200ms gap to avoid 503s on sites without an explicit
// rate-limit entry. Scoped to actor scraping only; doesn't affect scene scrapers.
var actorHostMutex sync.Map

func actorHostThrottle(ctx context.Context, host string) func() {
	ctx, span := XBVRTrace.Start(ctx, "scrape.actorHostThrottle")
	defer span.End()
	muxAny, _ := actorHostMutex.LoadOrStore(host, &sync.Mutex{})
	mux := muxAny.(*sync.Mutex)
	mux.Lock()
	time.Sleep(200 * time.Millisecond)
	return mux.Unlock
}

func GenericActorScrapers(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GenericActorScrapers")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Scraping Actor Details from Sites")

	commonDb, _ := models.GetCommonDB(ctx)

	scraperConfig := models.BuildActorScraperRules(ctx)

	var actors []models.Actor
	commonDb.Preload("Scenes").
		Where("id =1").
		Find(&actors)

	sqlcmd := ""

	var output []outputList
	switch commonDb.Dialector.Name() {
	// gets the list of an actors Urls for scraper and join to external_reference_links to see if the haven't been linked
	case "mysql":
		sqlcmd = `
		WITH actorlist AS (
			SELECT actors.id, trim('"' from JSON_EXTRACT(json_each.value, '$.url')) AS url, trim('"' from JSON_EXTRACT(json_each.value, '$.type')) AS linktype
			FROM actors
			CROSS JOIN JSON_TABLE(actors.urls, '$[*]' COLUMNS(value JSON PATH '$')) AS json_each
			WHERE urls like '% scrape%' and JSON_TYPE(actors.urls) = 'ARRAY'
		)
		SELECT actorlist.id, url, linktype
		FROM actorlist
		LEFT JOIN external_reference_links erl ON erl.internal_db_id = actorlist.id AND external_source = linktype
		where erl.id is null and linktype like '% scrape'
			`
	case "sqlite":
		sqlcmd = `
		with actorlist as (
			SELECT actors.id, json_extract(json_each.value, '$.url') as url, json_extract(json_each.value, '$.type') as linktype
			FROM actors, json_each(urls)
			WHERE urls like '% scrape%' and  json_type(urls) = 'array'
			and json_extract(json_each.value, '$.type') like '% scrape'
		)
		select actorlist.id, url, linktype from actorlist
		left join external_reference_links erl on erl.internal_db_id = actorlist.id and external_source = linktype
		where erl.id is null and linktype like '% scrape'
			`
	}

	processed := 0
	lastMessage := time.Now()
	commonDb.Raw(sqlcmd).Scan(&output)

	var wg sync.WaitGroup
	concurrentLimit := 10 // Maximum number of concurrent tasks

	semaphore = make(chan struct{}, concurrentLimit)
	actorSemMap := make(map[uint]chan struct{})

	for _, row := range output {
		wg.Add(1)
		go func(row outputList) {
			ctx, span := XBVRTrace.Start(ctx, "scrape.GenericActorScrapers.row")
			defer span.End()

			// Check if a semaphore exists for the actor (don't want to process 2 links for an actor at the same time)
			mutex.Lock()
			actorSem, exists := actorSemMap[row.Id]
			if !exists {
				// Create a new semaphore for the customer
				actorSem = make(chan struct{}, 1)
				actorSemMap[row.Id] = actorSem
			}
			mutex.Unlock()
			actorSem <- struct{}{} // Acquire the semaphore
			semaphore <- struct{}{}

			processAuthorLink(ctx, row, scraperConfig.GenericActorScrapingConfig, &wg)
			processed += 1
			<-actorSem

			if time.Since(lastMessage) > time.Duration(config.Config.Advanced.ProgressTimeInterval)*time.Second {
				tlog.InfoContext(ctx, "Scanned Actors Links to Sites", "processed", processed, "total", len(output))
				lastMessage = time.Now()
			}

		}(row)
	}
	wg.Wait()
	tlog.InfoContext(ctx, "Scraping Actors Completed")
}

func processAuthorLink(ctx context.Context, row outputList, siteRules map[string]models.GenericScraperRuleSet, wg *sync.WaitGroup) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.processAuthorLink")
	defer span.End()
	defer wg.Done()
	var actor models.Actor
	actor.GetIfExistByPK(ctx, row.Id)
	for source, rule := range siteRules {
		// this handles examples like 'vrphub-vrhush scrape' needing to match 'vrphub scrape'
		if strings.HasPrefix(row.Linktype, strings.TrimSuffix(source, " scrape")) {
			applyRules(ctx, row.Url, row.Linktype, rule, &actor, false)
		}
	}
	// Release the semaphore
	<-semaphore
}

func GenericSingleActorScraper(ctx context.Context, actorId uint, actorPage string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GenericSingleActorScraper")
	defer span.End()
	slog.InfoContext(ctx, "Scraping Actor Details", "url", actorPage)
	commonDb, _ := models.GetCommonDB(ctx)

	var actor models.Actor
	actor.ID = actorId
	got, _ := gorm.G[models.Actor](commonDb).Where("id = ?", actorId).First(ctx)
	actor = got
	scraperConfig := models.BuildActorScraperRules(ctx)

	var extRefLink models.ExternalReferenceLink
	commonDb.Preload("ExternalReference").
		Where(&models.ExternalReferenceLink{ExternalId: actorPage, InternalDbId: actor.ID}).
		First(&extRefLink)

	for source, rule := range scraperConfig.GenericActorScrapingConfig {
		if extRefLink.ExternalSource == source {
			applyRules(ctx, actorPage, source, rule, &actor, true)
		}
	}

	slog.InfoContext(ctx, "Scraping Actor Details completed", "url", actorPage)
}

// scrapes all the actors for the site, will overwrite existing actor details
func GenericActorScrapersBySite(ctx context.Context, site string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GenericActorScrapersBySite")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Scraping Actor Details", "site", site)

	commonDb, _ := models.GetCommonDB(ctx)
	scraperConfig := models.BuildActorScraperRules(ctx)

	er := models.ExternalReference{}
	scrapeId := er.DetermineActorScraperBySiteId(ctx, site)

	var actors []models.Actor
	commonDb.Debug().Select("DISTINCT actors.*").
		Joins("JOIN scene_cast ON scene_cast.actor_id = actors.id").
		Joins("JOIN scenes ON scenes.id = scene_cast.scene_id").
		Where("scenes.scraper_id = ?", site).
		Find(&actors)

	lastMessage := time.Now()
	for idx, actor := range actors {
		if time.Since(lastMessage) > time.Duration(config.Config.Advanced.ProgressTimeInterval)*time.Second {
			tlog.InfoContext(ctx, "Scanned actors", "processed", idx, "total", len(actors))
			lastMessage = time.Now()
		}

		// find the url for the actor for this site
		var extreflink models.ExternalReferenceLink
		extreflink, _ = gorm.G[models.ExternalReferenceLink](commonDb).Where(`internal_table = 'actors' and internal_db_id = ? and external_source = ?`, actor.ID, scrapeId).First(ctx)
		for source, rule := range scraperConfig.GenericActorScrapingConfig {
			if source == scrapeId {
				applyRules(ctx, extreflink.ExternalId, scrapeId, rule, &actor, true)
			}
		}
	}
	tlog.InfoContext(ctx, "Scraping Actor Details Completed")
}

func applyRules(ctx context.Context, actorPage string, source string, rules models.GenericScraperRuleSet, actor *models.Actor, overwrite bool) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.applyRules")
	defer span.End()
	actorCollector := CreateCollector(ctx, rules.Domain)

	data := make(map[string]string)
	actorChanged := false
	if rules.IsJson {
		actorCollector.OnResponse(func(r *colly.Response) {
			if r.StatusCode != 200 {
				return
			}
			resp := gjson.ParseBytes(r.Body)
			for _, rule := range rules.SiteRules {
				var results []string
				if rule.Native != nil {
					results = rule.Native(&resp)
				} else {
					results = []string{resp.Get(rule.Selector).String()}
					if len(rule.PostProcessing) > 0 {
						results[0] = postProcessing(ctx, rule, results[0], nil)
					}
				}

				for _, result := range results {
					if assignField(ctx, rule.XbvrField, result, actor, overwrite) {
						actorChanged = true
					}
					if data[rule.XbvrField] == "" {
						data[rule.XbvrField] = result
					} else {
						data[rule.XbvrField] = data[rule.XbvrField] + ", " + result
					}
				}
			}
		})
	} else {
		actorCollector.OnHTML(`html`, func(e *colly.HTMLElement) {
			for _, rule := range rules.SiteRules {
				var results []string
				if rule.Native != nil {
					results = rule.Native(e)
				} else {
					recordCnt := 1
					e.ForEach(rule.Selector, func(id int, e *colly.HTMLElement) {
						if !(rule.First.Present() && rule.First.OrElse(0) > recordCnt) || (rule.Last.Present() && recordCnt > rule.Last.OrElse(0)) {
							var result string
							switch rule.ResultType {
							case "text", "":
								result = strings.TrimSpace(e.Text)
							case "attr":
								result = strings.TrimSpace(e.Attr(rule.Attribute))
							case "html":
								result, _ = e.DOM.Html()
							}
							if len(rule.PostProcessing) > 0 {
								result = postProcessing(ctx, rule, result, e)
							}
							results = append(results, result)
						}
						recordCnt += 1
					})
				}

				for _, result := range results {
					if assignField(ctx, rule.XbvrField, result, actor, overwrite) {
						actorChanged = true
					}
					//log.Infof("set %s to %s", rule.XbvrField, result)
					if data[rule.XbvrField] == "" {
						data[rule.XbvrField] = result
					} else {
						data[rule.XbvrField] = data[rule.XbvrField] + ", " + result
					}
				}
			}
		})
	}
	url, _ := url.Parse(actorPage)
	release := actorHostThrottle(ctx, url.Host)
	if rules.IsJson {
		ScraperRateLimiterWait(ctx, url.Host)
		err := actorCollector.Request("GET", actorPage, nil, nil, nil)
		ScraperRateLimiterCheckErrors(ctx, url.Host, err)
	} else {
		WaitBeforeVisit(ctx, url.Host, actorCollector.Visit, actorPage)
	}
	release()
	var extref models.ExternalReference
	var extreflink models.ExternalReferenceLink

	commonDb, _ := models.GetCommonDB(ctx)
	commonDb.Preload("ExternalReference").
		Where(&models.ExternalReferenceLink{ExternalSource: source, InternalDbId: actor.ID}).
		First(&extreflink)
	extref = extreflink.ExternalReference

	if actorChanged || extref.ID == 0 {
		actor.Save(ctx)
		dataJson, _ := json.Marshal(data)

		extrefLink := []models.ExternalReferenceLink{{InternalTable: "actors", InternalDbId: actor.ID, InternalNameId: actor.Name, ExternalSource: source, ExternalId: actorPage}}
		extref = models.ExternalReference{ID: extref.ID, XbvrLinks: extrefLink, ExternalSource: source, ExternalId: actorPage, ExternalURL: actorPage, ExternalDate: time.Now(), ExternalData: string(dataJson)}
		extref.AddUpdateWithId(ctx)
	} else {
		extref.ExternalDate = time.Now()
		extref.AddUpdateWithId(ctx)
	}
}
func getSubRuleResult(ctx context.Context, rule models.GenericActorScraperRule, e *colly.HTMLElement) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getSubRuleResult")
	defer span.End()
	recordCnt := 1
	var result string
	e.ForEach(rule.Selector, func(id int, e *colly.HTMLElement) {
		if (rule.First.Present() && rule.First.OrElse(0) > recordCnt) || (rule.Last.Present() && recordCnt > rule.Last.OrElse(0)) {
		} else {
			switch rule.ResultType {
			case "text", "":
				result = strings.TrimSpace(e.Text)
			case "attr":
				result = strings.TrimSpace(e.Attr(rule.Attribute))
			}
			if len(rule.PostProcessing) > 0 {
				result = postProcessing(ctx, rule, result, e)
			}
		}
		recordCnt += 1
	})
	return result
}

func assignField(ctx context.Context, field string, value string, actor *models.Actor, overwrite bool) bool {
	ctx, span := XBVRTrace.Start(ctx, "scrape.assignField")
	defer span.End()
	changed := false
	switch field {
	case "birth_date":
		// check Birth date is not in the last 15 years, some sites just set the BirthDay to the current date when created
		// also don't trust existing birth_dates on Jan 1, probably a site been lazy
		t, err := time.Parse("2006-01-02", value)
		if err == nil && (overwrite || actor.BirthDate.IsZero() || (actor.BirthDate.Month() == 1 && actor.BirthDate.Day() == 1)) && t.Before(time.Now().AddDate(-15, 0, 0)) && externalreference.CheckAndSetDateActorField(ctx, &actor.BirthDate, field, value, actor.ID) {
			actor.BirthDate = t
			changed = true
		}
	case "height":
		num, _ := strconv.Atoi(value)
		if (overwrite || actor.Height == 0) && num > 0 && externalreference.CheckAndSetIntActorField(ctx, &actor.Height, field, num, actor.ID) {
			actor.Height = num
			changed = true
		}
	case "weight":
		num, _ := strconv.Atoi(value)
		if (overwrite || actor.Weight == 0) && num > 0 && externalreference.CheckAndSetIntActorField(ctx, &actor.Weight, field, num, actor.ID) {
			actor.Weight = num
			changed = true
		}
	case "nationality":
		if (overwrite || actor.Nationality == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.Nationality, field, value, actor.ID) {
			actor.Nationality = value
			changed = true
		}
	case "ethnicity":
		if (overwrite || actor.Ethnicity == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.Ethnicity, field, value, actor.ID) {
			switch strings.ToLower(value) {
			case "white":
				value = "Caucasian"
			}
			actor.Ethnicity = value
			changed = true
		}
	case "gender":
		if (overwrite || actor.Gender == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.Gender, field, value, actor.ID) {
			actor.Gender = value
			changed = true
		}
	case "band_size":
		num, _ := strconv.Atoi(value)
		if (overwrite || actor.BandSize == 0) && num > 0 && externalreference.CheckAndSetIntActorField(ctx, &actor.BandSize, field, num, actor.ID) {
			actor.BandSize = num
			changed = true
		}
	case "waist_size":
		num, _ := strconv.Atoi(value)
		if (overwrite || actor.WaistSize == 0) && num > 0 && externalreference.CheckAndSetIntActorField(ctx, &actor.WaistSize, field, num, actor.ID) {
			actor.WaistSize = num
			changed = true
		}
	case "hip_size":
		num, _ := strconv.Atoi(value)
		if (overwrite || actor.HipSize == 0) && num > 0 && externalreference.CheckAndSetIntActorField(ctx, &actor.HipSize, field, num, actor.ID) {
			actor.HipSize = num
			changed = true
		}
	case "cup_size":
		if (overwrite || actor.CupSize == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.CupSize, field, value, actor.ID) {
			actor.CupSize = value
			changed = true
		}
	case "eye_color":
		if (overwrite || actor.EyeColor == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.EyeColor, field, value, actor.ID) {
			actor.EyeColor = value
			changed = true
		}
	case "hair_color":
		if (overwrite || actor.HairColor == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.HairColor, field, value, actor.ID) {
			actor.HairColor = value
			changed = true
		}
	case "biography":
		if (overwrite || actor.Biography == "") && value > "" && externalreference.CheckAndSetStringActorField(ctx, &actor.Biography, field, value, actor.ID) {
			actor.Biography = value
			changed = true
		}
	case "image_url":
		if actor.AddToImageArray(ctx, value) {
			changed = true
		}
		if value != "" && (actor.ImageUrl == "" || (overwrite && !actor.CheckForSetImage(ctx))) {
			//if (overwrite || actor.ImageUrl == "" ) && value != ""  && !actor.CheckForSetImage(ctx) {
			actor.ImageUrl = value
			changed = true
		}
	case "images":
		if !actor.CheckForUserDeletes(ctx, "images", value) && actor.AddToImageArray(ctx, value) {
			changed = true
		}
	case "aliases":
		value = strings.Replace(value, ";", ",", -1)
		array := strings.Split(value, ",")
		for _, item := range array {
			if !actor.CheckForUserDeletes(ctx, "aliases", strings.TrimSpace(item)) && actor.AddToAliases(ctx, strings.TrimSpace(item)) {
				changed = true
			}
		}
	case "urls":
		value = strings.Replace(value, ";", ",", -1)
		array := strings.Split(value, ",")
		for _, item := range array {
			if actor.AddToActorUrlArray(ctx, models.ActorLink{Url: strings.TrimSpace(item)}) {
				changed = true
			}
		}
	case "piercings":
		value = strings.Replace(value, ";", ",", -1)
		array := strings.Split(value, ",")
		for _, item := range array {
			if !actor.CheckForUserDeletes(ctx, "piercings", strings.TrimSpace(item)) && actor.AddToPiercings(ctx, strings.TrimSpace(item)) {
				changed = true
			}
		}
	case "tattoos":
		value = strings.Replace(value, ";", ",", -1)
		array := strings.Split(value, ",")
		for _, item := range array {
			if !actor.CheckForUserDeletes(ctx, "tattoos", strings.TrimSpace(item)) && actor.AddToTattoos(ctx, strings.TrimSpace(item)) {
				changed = true
			}
		}
	case "start_year":
		num, _ := strconv.Atoi(value)
		// alow the start year to move back, as sites may only list when the actor started with them
		if (overwrite || actor.StartYear == 0 || actor.StartYear > num) && num > 0 {
			actor.StartYear = num
			changed = true
		}
	case "end_year":
		num, _ := strconv.Atoi(value)
		if (overwrite || actor.StartYear == 0) && num > 0 {
			actor.StartYear = num
			changed = true
		}
	}
	return changed
}
func getRegexResult(ctx context.Context, value string, pattern string, pos int) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getRegexResult")
	defer span.End()
	re := regexp.MustCompile(pattern)
	if pos == 0 {
		return re.FindString(value)
	} else {
		groups := re.FindStringSubmatch(value)
		if len(groups) < pos+1 {
			return ""
		}
		return re.FindStringSubmatch(value)[pos]
	}

}

func postProcessing(ctx context.Context, rule models.GenericActorScraperRule, value string, htmlElement *colly.HTMLElement) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.postProcessing")
	defer span.End()
	for _, postprocessing := range rule.PostProcessing {
		switch postprocessing.Function {
		case "Lookup Country":
			value = getCountryCode(ctx, value)
		case "Parse Date":
			t, err := time.Parse(postprocessing.Params[0], strings.Replace(strings.Replace(strings.Replace(strings.Replace(value, "1st", "1", -1), "nd", "", -1), "rd", "", -1), "th", "", -1))
			if err != nil {
				return ""
			}
			value = t.Format("2006-01-02")
		case "inch to cm":
			num, _ := strconv.ParseFloat(value, 64)
			num = num * 2.54
			value = strconv.Itoa(int(math.Round(num)))
		case "Feet+Inches to cm":
			// param 1 regex, param 2 feet pos, param 3 inches pos
			re := regexp.MustCompile(postprocessing.Params[0])
			matches := re.FindStringSubmatch(value)
			if len(matches) >= 3 {
				feetpos, _ := strconv.Atoi(postprocessing.Params[1])
				inchpos, _ := strconv.Atoi(postprocessing.Params[2])
				feet, _ := strconv.Atoi(matches[feetpos])
				inches, _ := strconv.Atoi(matches[inchpos])
				num := float64(feet*12+inches) * 2.54
				value = strconv.Itoa(int(math.Round(num)))
			}
		case "lbs to kg":
			num, _ := strconv.ParseFloat(value, 64)
			const conversionFactor float64 = 0.453592
			value = strconv.Itoa(int(math.Round(float64(num) * conversionFactor)))
		case "jsonString":
			value = strings.TrimSpace(html.UnescapeString(gjson.Get(value, postprocessing.Params[0]).String()))
		case "RegexString":
			pos, _ := strconv.Atoi(postprocessing.Params[1])
			value = getRegexResult(ctx, value, postprocessing.Params[0], pos)
		case "RegexReplaceAll":
			// tip to add a Prefix or Suffix, use `Prefix$0Suffix`
			regex := regexp.MustCompile(postprocessing.Params[0])
			value = regex.ReplaceAllString(value, postprocessing.Params[1])
		case "Replace":
			value = strings.Replace(value, postprocessing.Params[0], postprocessing.Params[1], 1)
		case "AbsoluteUrl":
			value = htmlElement.Request.AbsoluteURL(value)
		case "RemoveQueryParams":
			if urlValue, err := url.Parse(value); err == nil {
				urlValue.RawQuery = ""
				value = urlValue.String()
			}
		case "CollyForEach":
			value = getSubRuleResult(ctx, postprocessing.SubRule, htmlElement)
		case "DOMNext":
			value = strings.TrimSpace(htmlElement.DOM.Next().Text())
		case "DOMNextText":
			node := htmlElement.DOM.Get(0)
			textNodeType := nethtml.TextNode
			nextSibling := node.NextSibling

			if nextSibling != nil && nextSibling.Type == textNodeType {
				value = strings.TrimSpace(nextSibling.Data)
			}
		case "SetWhenValueContains":
			searchValue := postprocessing.Params[0]
			newValue := postprocessing.Params[1]

			if strings.Contains(value, searchValue) {
				value = newValue
			}
		case "SetWhenValueNotContains":
			searchValue := postprocessing.Params[0]
			newValue := postprocessing.Params[1]

			if !strings.Contains(value, searchValue) {
				value = newValue
			}
		case "UnescapeString":
			value = html.UnescapeString(value)
		}
	}
	return value
}

func substr(ctx context.Context, s string, start, end int) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.substr")
	defer span.End()
	counter, startIdx := 0, 0
	for i := range s {
		if counter == start {
			startIdx = i
		}
		if counter == end {
			return s[startIdx:i]
		}
		counter++
	}
	return s[startIdx:]
}

func getCountryCode(ctx context.Context, countryName string) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getCountryCode")
	defer span.End()
	countryName = strings.Trim(countryName, " ")
	switch strings.ToLower(countryName) {
	case "united states", "american", "us":
		return "US"
	case "english", "scottish":
		return "GB"
	default:
		if countryName == "" {
			return ""
		}
		code, err := lookupCountryCode(ctx, countryName)
		if err != nil {
			return countryName
		} else {
			return code
		}
	}
}

func lookupCountryCode(ctx context.Context, countryName string) (ret1 string, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.lookupCountryCode")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	// Construct the API URL with the country name as a query parameter
	apiURL := fmt.Sprintf("https://restcountries.com/v2/name/%s", url.PathEscape(countryName))

	// Send a GET request to the API and decode the JSON response
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := ScraperHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var countries []struct {
		Alpha2Code string `json:"alpha2Code"`
	}
	err = json.NewDecoder(resp.Body).Decode(&countries)
	if err != nil {
		return "", err
	}

	// Check if a country code was found
	if len(countries) == 0 {
		return "", fmt.Errorf("no country code found for %s", countryName)
	}

	return countries[0].Alpha2Code, nil
}
