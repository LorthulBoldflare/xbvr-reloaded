package scrape

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	. "github.com/xbapps/xbvr/pkg/otel"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/externalreference"
	"github.com/xbapps/xbvr/pkg/models"
	"gorm.io/gorm"
)

type Site struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Regex       string `json:"regex"`
	ValidTypes  string `json:"valid_types"`
}

type QueryScenesResponse struct {
	Count  int                 `json:"count"`
	Scenes []models.StashScene `json:"scenes"`
}

type QueryScenesData struct {
	QueryScenes QueryScenesResponse `json:"queryScenes"`
}

type QueryScenesResult struct {
	Data QueryScenesData `json:"data"`
}
type FindScenesData struct {
	Scene models.StashScene `json:"findScene"`
}
type FindScenesResult struct {
	Data FindScenesData `json:"data"`
}

type FindStudioResponse struct {
	Studio models.StashStudio `json:"studio"`
}

type FindStudioData struct {
	Studio models.StashStudio `json:"findStudio"`
}
type FindStudioResult struct {
	Data FindStudioData `json:"data"`
}

type FindPerformerResult struct {
	Data FindPerformerData `json:"data"`
}
type FindPerformerData struct {
	Performer models.StashPerformer `json:"findPerformer"`
}
type SearchPerformerResult struct {
	Data SearchPerformerData `json:"data"`
}
type SearchPerformerData struct {
	Performers []models.StashPerformer `json:"searchPerformer"`
}

type QueryPerformerResult struct {
	Data QueryPerformerResultTypeData `json:"data"`
}
type QueryPerformerResultTypeData struct {
	QueryPerformers QueryPerformerResultType `json:"queryPerformers"`
}
type QueryPerformerResultType struct {
	Count      int                     `json:"count"`
	Performers []models.StashPerformer `json:"performers"`
}
type FindSceneResult struct {
	Data FindSceneData `json:"data"`
}
type FindSceneData struct {
	Scene models.StashScene `json:"findScene"`
}
type FindPerformerScenesData struct {
	Performer models.StashPerformer `json:"findPerformer"`
}
type FindPerformerScenesResult struct {
	Data FindPerformerScenesData `json:"data"`
}
type Image struct {
	ID     string `json:"id"`
	Url    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

const sceneFieldList = `
id
title
details
release_date
date
updated
urls{
  url
  type
  site {
	  id
	  name
	  description
	  url
	  regex
	  valid_types
  }
}
studio{
	id
	name
	updated
	parent { id }
}
images{
  url
  width
  height
}
performers{
  performer{
	id
	updated
	gender
	name
	aliases
  }
  as
}
fingerprints{
  hash
  duration
  submissions
}
duration
  tags {
    id
	name
}
code  
deleted
`

var Config models.ActorScraperConfig

func StashDb(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.StashDb")
	defer span.End()
	if config.Config.Advanced.StashApiKey == "" {
		return
	}
	tlog := slog.With("task", "scrape")
	scraperID := "stashdb"
	siteID := "stashdb"
	logScrapeStart(ctx, scraperID, siteID)

	var sites []models.Site
	db, _ := models.GetDB(ctx)

	Config = models.BuildActorScraperRules(ctx)
	sites, _ = gorm.G[models.Site](db).Where("scrape_stash = ?", true).Order("id").Find(ctx)

	for _, site := range sites {
		tlog.InfoContext(ctx, "Scraping stash studio", "site", site.Name)
		sitename := site.Name
		if i := strings.Index(sitename, " ("); i != -1 {
			sitename = sitename[:i]
		}
		studio := FindStashdbStudio(ctx, sitename, "name")

		sitecfg, cfgExists := Config.StashSceneMatching[site.ID]
		if !cfgExists && studio.Data.Studio.ID != "" {
			sitecfg = []models.StashSiteConfig{models.StashSiteConfig{StashId: studio.Data.Studio.ID}}
		}

		// check for a config entry if site not found
		for _, cfgEntry := range sitecfg {
			studio = FindStashdbStudio(ctx, cfgEntry.StashId, "id")
			siteConfig := Config.StashSceneMatching[site.ID]
			var ext models.ExternalReference
			ext.FindExternalId(ctx, "stashdb studio", studio.Data.Studio.ID)
			if ext.ID == 0 || studio.Data.Studio.Updated.UTC().Sub(ext.ExternalDate.UTC()).Seconds() > 1 {
				jsonData, _ := json.MarshalIndent(studio.Data.Studio, "", "  ")
				ext := models.ExternalReference{ExternalSource: "stashdb studio", ExternalURL: "https://stashdb.org/studios/" + studio.Data.Studio.ID,
					ExternalId: studio.Data.Studio.ID, ExternalDate: studio.Data.Studio.Updated, ExternalData: string(jsonData),
					XbvrLinks: []models.ExternalReferenceLink{{InternalTable: "sites", InternalNameId: site.ID, ExternalSource: "stashdb studio", ExternalId: studio.Data.Studio.ID}}}
				ext.AddUpdateWithId(ctx)
			}
			processStudioPerformers(ctx, studio.Data.Studio.ID)
			parentId := ""
			tagFilterId := ""
			if siteConfig != nil {
				parentId = siteConfig[0].ParentId
				tagFilterId = siteConfig[0].TagIdFilter
			}
			scenes := getScenes(ctx, studio.Data.Studio.ID, parentId, tagFilterId)
			saveScenesToExternalReferences(ctx, scenes, studio.Data.Studio.ID)
		}
		if sitecfg == nil {
			slog.InfoContext(ctx, "No Stash Studio matching", "site", site.Name)
		} else {
			tlog.InfoContext(ctx, "Scrape of Stashdb completed")
		}
	}
}

func GetStashDbScene(ctx context.Context, stashId string) FindScenesResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetStashDbScene")
	defer span.End()
	var result FindScenesResult
	if config.Config.Advanced.StashApiKey == "" {
		return result
	}
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Scraping stash scene", "stashId", stashId)
	query := `
		query  findScene($id: ID!) {
			findScene(id: $id) {
	` + sceneFieldList + `
		  }
		  }
		  `
	variables := stashVarsJSON(ctx, map[string]interface{}{"id": stashId})
	resp := CallStashDb(ctx, query, variables)
	json.Unmarshal(resp, &result)

	tlog.InfoContext(ctx, "Scrape of Stashdb completed")
	return result
}

func FindStashdbStudio(ctx context.Context, studio string, field string) FindStudioResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.FindStashdbStudio")
	defer span.End()
	fieldType := "String"
	if field == "id" {
		fieldType = "ID"
	}

	query := `
	query  findStudio($` + field + `: ` + fieldType + `) {
		findStudio(` + field + `: $` + field + `) {
			id
			name
		  	parent {
				name
				id
			}
			updated
		}
	}
	`

	// Define the variables needed for your query as a Go map
	variables := stashVarsJSON(ctx, map[string]interface{}{field: studio})

	resp := CallStashDb(ctx, query, variables)
	var data FindStudioResult
	json.Unmarshal(resp, &data)
	return data
}

// maxStudioPerformerPages bounds performer pagination so a miscounting or
// misbehaving API response cannot loop forever.
const maxStudioPerformerPages = 1000

func processStudioPerformers(ctx context.Context, studioId string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.processStudioPerformers")
	defer span.End()
	page := 1
	performerList := getPerformersPage(ctx, studioId, page)
	for len(performerList.Data.QueryPerformers.Performers) < performerList.Data.QueryPerformers.Count {
		page += 1
		if page > maxStudioPerformerPages {
			slog.WarnContext(ctx, "Stopped paging performers for studio", "studioId", studioId, "pages", page-1, "fetched", len(performerList.Data.QueryPerformers.Performers), "total", performerList.Data.QueryPerformers.Count)
			break
		}
		nextList := getPerformersPage(ctx, studioId, page)
		if len(nextList.Data.QueryPerformers.Performers) == 0 {
			slog.InfoContext(ctx, "No performers returned for studio, stopping pagination", "studioId", studioId, "page", page)
			break
		}
		performerList.Data.QueryPerformers.Performers = append(performerList.Data.QueryPerformers.Performers, nextList.Data.QueryPerformers.Performers...)
	}

	for _, performer := range performerList.Data.QueryPerformers.Performers {
		UpdatePerformer(ctx, performer)
	}
}
func getPerformersPage(ctx context.Context, studioId string, page int) QueryPerformerResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getPerformersPage")
	defer span.End()
	query := `
		query  queryPerformers($input: PerformerQueryInput!) {
			queryPerformers(input: $input) {
				count
					performers {
						id
						updated
						gender
						name
					}		  
				}
			}`
	// Define the variables needed for your query as a Go map
	variables := StashVariablesJSON(ctx, map[string]interface{}{
		"studio_id": studioId,
		"page":      page,
		"per_page":  100,
	})

	resp := CallStashDb(ctx, query, variables)
	var data QueryPerformerResult
	json.Unmarshal(resp, &data)
	return data

}
func getScenes(ctx context.Context, studioId string, parentId string, tagId string) QueryScenesResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getScenes")
	defer span.End()
	// find the most recent scene from the database
	db, _ := models.GetDB(ctx)
	var lastUpdate models.ExternalReference
	lastUpdate, _ = gorm.G[models.ExternalReference](db).Where("external_source = ? and external_data like ?", "stashdb scene", "%"+studioId+"%").Order("external_date DESC").First(ctx)
	const count = 25

	page := 1
	var sceneList QueryScenesResult
	var nextList QueryScenesResult
	var variables string
	if parentId != "" {
		variables = getParentSceneQueryVariable(ctx, parentId, tagId, page, count)
	} else {
		variables = getStudioSceneQueryVariable(ctx, studioId, page, count)
	}
	sceneList = GetScenePage(ctx, variables)
	nextList = sceneList
	for len(nextList.Data.QueryScenes.Scenes) > 0 &&
		len(sceneList.Data.QueryScenes.Scenes) < sceneList.Data.QueryScenes.Count && // {
		lastUpdate.ExternalDate.Before(sceneList.Data.QueryScenes.Scenes[len(sceneList.Data.QueryScenes.Scenes)-1].Studio.Updated) {
		page += 1
		if parentId != "" {
			variables = getParentSceneQueryVariable(ctx, parentId, tagId, page, count)
		} else {
			variables = getStudioSceneQueryVariable(ctx, studioId, page, count)
		}
		nextList = GetScenePage(ctx, variables)
		sceneList.Data.QueryScenes.Scenes = append(sceneList.Data.QueryScenes.Scenes, nextList.Data.QueryScenes.Scenes...)
	}
	return sceneList
}

// Builds a query variable to get scenes from the Studio
func getStudioSceneQueryVariable(ctx context.Context, studioId string, page int, count int) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getStudioSceneQueryVariable")
	defer span.End()
	return StashVariablesJSON(ctx, map[string]interface{}{
		"studios": map[string]interface{}{
			"modifier": "EQUALS",
			"value":    studioId,
		},
		"page":     page,
		"per_page": count,
		"sort":     "UPDATED_AT",
	})
}

// Builds a query variable to get scenes from the Parent Studio
// Uses the tagId to filter just scenes tag as Virtual Reality
func getParentSceneQueryVariable(ctx context.Context, parentId string, tagId string, page int, count int) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getParentSceneQueryVariable")
	defer span.End()
	input := map[string]interface{}{
		"parentStudio": parentId,
		"page":         page,
		"per_page":     count,
		"sort":         "UPDATED_AT",
	}
	if tagId != "" {
		input["tags"] = map[string]interface{}{
			"value":    tagId,
			"modifier": "INCLUDES",
		}
	}
	return StashVariablesJSON(ctx, input)
}

// calls graphql scene query and return a list of scenes
func GetScenePage(ctx context.Context, variables string) QueryScenesResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetScenePage")
	defer span.End()
	query := `
	query  queryScenes($input: SceneQueryInput!) {
		queryScenes(input: $input) {
		  count
		 scenes{
		  id
		  title
		  details
		  release_date
		  date
		  updated
		  urls{
			url
			type
			site {
                id
                name
                description
                url
                regex
                valid_types
            }
		  }
		  studio{
			  id
			  name
			  updated
			  parent {
				id
				name  
			  }
		  }
		  images{
			url
			width
			height
		  }
		  performers{
			performer{
			  id
			  updated
			  gender
			  name
			  aliases
			  images{
				url
				width
				height
			  }
			}
			as
		  }
		  fingerprints{
			hash
			duration
			submissions
		  }
		  tags {
			id
			name
		  }
		  duration
		  code  
		  deleted
		}
	  }
	  }
	  `

	// Define the variables needed for your query as a Go map
	resp := CallStashDb(ctx, query, variables)
	var data QueryScenesResult
	json.Unmarshal(resp, &data)
	return data
}

func GetSceneFromStash(ctx context.Context, sceneId string) models.StashScene {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetSceneFromStash")
	defer span.End()
	variables := stashVarsJSON(ctx, map[string]interface{}{"id": sceneId})
	query := `
	 query  findScene($id: ID!) {
		findScene(id: $id) {
			id
		   title
		   details
		   release_date
		   date
		   updated
		   urls{
			 url
			 type
			 site {
				 id
				 name
				 description
				 url
				 regex
				 valid_types
			 }
		   }
		   studio{
			   id
			   name
			   updated
			   parent {
				 id
				 name  
			   }
		   }
		   images{
			 url
			 width
			 height
		   }
		   performers{
			 performer{
			   id
			   updated
			   gender
			   name
			   aliases
			   images{
				 url
				 width
				 height
			   }
			 }
			 as
		   }
		   fingerprints{
			 hash
			 duration
			 submissions
		   }
		   tags {
			 id
			 name
		   }
		   duration
		   code  
		   deleted
		 }
	   }
	   `

	// Define the variables needed for your query as a Go map
	resp := CallStashDb(ctx, query, variables)
	var data FindSceneResult
	json.Unmarshal(resp, &data)
	return data.Data.Scene
}

func saveScenesToExternalReferences(ctx context.Context, scenes QueryScenesResult, studioId string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.saveScenesToExternalReferences")
	defer span.End()
	tlog := slog.With("task", "scrape")
	startTime := time.Now()
	nextProgressTime := startTime.Add(1 * time.Minute)

	db, _ := models.GetDB(ctx)

	// loop in reverse, we only get scenes since the last update, so we must process from the oldest to the newest
	// in case the user shuts down while processing
	for idx := len(scenes.Data.QueryScenes.Scenes) - 1; idx >= 0; idx-- {
		scene := scenes.Data.QueryScenes.Scenes[idx]
		var xbvrId uint
		var xbvrSceneId string

		// have to set the Studio in case the scene is from a Parent Studio with a different Id
		scene.Studio.ID = studioId
		// check if it's time to print a progress message
		if time.Now().After(nextProgressTime) {
			tlog.InfoContext(ctx, "Processing scene for StashDb", "index", len(scenes.Data.QueryScenes.Scenes)-idx, "total", len(scenes.Data.QueryScenes.Scenes), "studio", scene.Studio.Name)
			nextProgressTime = nextProgressTime.Add(1 * time.Minute)
		}
		var existingRef models.ExternalReference
		existingRef.FindExternalId(ctx, "stashdb scene", scene.ID)
		if existingRef.ID != 0 && scene.Updated.UTC().Sub(existingRef.ExternalDate.UTC()).Seconds() < 1 {
			continue
		}

		jsonData, _ := json.MarshalIndent(scene, "", "  ")

		// chek if we have the performers, may not in the case of loading scenes from the parent studio
		for _, performer := range scene.Performers {
			UpdatePerformer(ctx, performer.Performer)
		}

		// see if we can link to an xbvr scene based on the urls
		for _, url := range scene.URLs {
			if url.Type == "STUDIO" {
				var xbvrScene models.Scene
				url_no_slash := strings.TrimRight(url.URL, "/")
				db.Where("scene_url like ? or scene_url like ?", url_no_slash, url_no_slash+"/").Preload("Cast").Find(&xbvrScene)
				if xbvrScene.ID != 0 {
					xbvrId = xbvrScene.ID
					xbvrSceneId = xbvrScene.SceneID
				}
			}
		}

		var xbrLink []models.ExternalReferenceLink
		if xbvrId != 0 {
			xbrLink = append(xbrLink, models.ExternalReferenceLink{InternalTable: "scenes", InternalDbId: xbvrId, InternalNameId: xbvrSceneId, ExternalSource: "stashdb scene", ExternalId: scene.ID, MatchType: 10})
		}
		ext := models.ExternalReference{ExternalSource: "stashdb scene", ExternalURL: "https://stashdb.org/scenes/" + scene.ID, ExternalId: scene.ID, ExternalDate: scene.Updated, ExternalData: string(jsonData),
			XbvrLinks: xbrLink}
		ext.AddUpdateWithId(ctx)
	}
}

func UpdatePerformer(ctx context.Context, newPerformer models.StashPerformer) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.UpdatePerformer")
	defer span.End()
	var ext models.ExternalReference
	ext.FindExternalId(ctx, "stashdb performer", newPerformer.ID)
	var oldPerformer models.StashPerformer
	json.Unmarshal([]byte(ext.ExternalData), &oldPerformer)
	if ext.ID == 0 || newPerformer.Updated.UTC().Sub(oldPerformer.Updated.UTC()).Seconds() > 1 {
		fullDetails := GetStashPerformer(ctx, newPerformer.ID).Data.Performer
		jsonData, _ := json.MarshalIndent(fullDetails, "", "  ")
		newext := models.ExternalReference{ExternalSource: "stashdb performer", ExternalURL: "https://stashdb.org/performers/" + fullDetails.ID, ExternalId: fullDetails.ID, ExternalDate: fullDetails.Updated, ExternalData: string(jsonData)}
		if ext.ID != 0 {
			newext.XbvrLinks = ext.XbvrLinks
		}
		newext.AddUpdateWithId(ctx)
		for _, link := range newext.XbvrLinks {
			externalreference.UpdateXbvrActor(ctx, fullDetails, link.InternalDbId)
		}

	}
}

func RefreshPerformer(ctx context.Context, performerId string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.RefreshPerformer")
	defer span.End()
	if config.Config.Advanced.StashApiKey == "" {
		return
	}
	var ext models.ExternalReference
	ext.FindExternalId(ctx, "stashdb performer", performerId)
	fullDetails := GetStashPerformer(ctx, performerId).Data.Performer
	if fullDetails.ID == "" {
		return
	}
	jsonData, _ := json.MarshalIndent(fullDetails, "", "  ")
	newext := models.ExternalReference{ExternalSource: "stashdb performer", ExternalURL: "https://stashdb.org/performers/" + fullDetails.ID, ExternalId: fullDetails.ID, ExternalDate: fullDetails.Updated, ExternalData: string(jsonData)}
	if ext.ID != 0 {
		newext.XbvrLinks = ext.XbvrLinks
	}
	newext.AddUpdateWithId(ctx)
	for _, link := range newext.XbvrLinks {
		externalreference.UpdateXbvrActor(ctx, fullDetails, link.InternalDbId)
	}
}

func GetStashPerformer(ctx context.Context, performer string) FindPerformerResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetStashPerformer")
	defer span.End()

	query := `
	query  findPerformer($id: ID!) {
		findPerformer(id: $id) {
  id
  name
  disambiguation
  aliases
  gender
  urls{
      url
      type
      site {
          id
          name
          description
          regex
          valid_types
      }
  }
  birth_date
  age
  ethnicity
  country
  eye_color
  hair_color
  height
  cup_size
  band_size
  waist_size
  hip_size
  breast_type
  career_start_year
  career_end_year
  tattoos { 
      description
      location
       }
  piercings { 
      description
      location
       }
  images{
      id
      url
      width
      height
      }
  
  deleted
  merged_ids
  created
  updated

	  }
	  }
	`

	// Define the variables needed for your query as a Go map
	var data FindPerformerResult
	variables := stashVarsJSON(ctx, map[string]interface{}{"id": performer})
	resp := CallStashDb(ctx, query, variables)
	err := json.Unmarshal(resp, &data)
	if err != nil {
		slog.ErrorContext(ctx, "Eror extracting actor json", "error", err)
	}
	return data
}
func SearchStashPerformer(ctx context.Context, performer string) SearchPerformerResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.SearchStashPerformer")
	defer span.End()

	query := `
	query SearchAll($term: String!, $limit: Int = 100) 
		{ searchPerformer(term: $term, limit: $limit) {
  id
  name
  disambiguation
  aliases
  gender
  birth_date
  age
  ethnicity
  country
  eye_color
  hair_color
  height
  cup_size
  band_size
  waist_size
  hip_size
  breast_type
  career_start_year
  career_end_year
  studios {
    scene_count
    studio { 
	  name 
	  id
	}
}
  images{
      id
      url
      width
      height
      }
  
  deleted
  merged_ids
  created
  updated

	  }
	  }
	`

	// Define the variables needed for your query as a Go map
	var data SearchPerformerResult
	variables := stashVarsJSON(ctx, map[string]interface{}{"term": performer})
	resp := CallStashDb(ctx, query, variables)
	err := json.Unmarshal(resp, &data)
	if err != nil {
		slog.ErrorContext(ctx, "Eror extracting actor json", "error", err)
	}
	return data
}

func GetStashPerformerFull(ctx context.Context, performer string) FindPerformerScenesResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.GetStashPerformerFull")
	defer span.End()

	query := `
	query  findPerformer($id: ID!) {
		findPerformer(id: $id) {
  id
  name
  disambiguation
  aliases
  gender
  birth_date
  images{
      id
      url
      width
      height
      }  
  studios {
    scene_count
    studio { 
	  name 
	  id
	}
  }
  deleted
  created
  updated
  scenes {
  	id
	title
	details
	release_date
	date	
	studio{
		id
		name		
	}
		studio {
			name 
			id
			}
	images{
		url
		width
		height
	}
	duration
	deleted
	}
}
 }
`

	// Define the variables needed for your query as a Go map
	var data FindPerformerScenesResult
	variables := stashVarsJSON(ctx, map[string]interface{}{"id": performer})
	resp := CallStashDb(ctx, query, variables)
	err := json.Unmarshal(resp, &data)
	if err != nil {
		slog.ErrorContext(ctx, "Eror extracting actor json", "error", err)
	}
	return data
}

// StashVariablesJSON builds the JSON variables payload for a StashDB GraphQL
// call from a map, replacing error-prone string concatenation. The provided
// input is wrapped as {"input": {...}}, the shape used by StashDB queries.
func StashVariablesJSON(ctx context.Context, input map[string]interface{}) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.StashVariablesJSON")
	defer span.End()
	b, err := json.Marshal(map[string]interface{}{"input": input})
	if err != nil {
		slog.ErrorContext(ctx, "failed to marshal stashdb query variables", "error", err)
		return "{}"
	}
	return string(b)
}

// stashVarsJSON marshals GraphQL variables of any shape.
func stashVarsJSON(ctx context.Context, vars map[string]interface{}) string {
	ctx, span := XBVRTrace.Start(ctx, "scrape.stashVarsJSON")
	defer span.End()
	b, err := json.Marshal(vars)
	if err != nil {
		slog.ErrorContext(ctx, "failed to marshal stashdb query variables", "error", err)
		return "{}"
	}
	return string(b)
}

func CallStashDb(ctx context.Context, query string, rawVariables string) []byte {
	ctx, span := XBVRTrace.Start(ctx, "scrape.CallStashDb")
	defer span.End()
	var variables map[string]interface{}
	json.Unmarshal([]byte(rawVariables), &variables)

	// Convert the variables map to JSON
	jsonVariables, _ := json.Marshal(variables)

	// Create an HTTP POST request to send the GraphQL query to the endpoint
	req, err := http.NewRequestWithContext(ctx, "POST", "https://stashdb.org/graphql", bytes.NewBuffer([]byte(fmt.Sprintf(`{"query":%q,"variables":%s}`, query, jsonVariables))))
	if err != nil {
		slog.InfoContext(ctx, "error geting new request in callStashDb", "error", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("ApiKey", config.Config.Advanced.StashApiKey)

	callClient := func() []byte {
		resp, err := ScraperHTTPClient.Do(req)
		if err != nil {
			slog.InfoContext(ctx, "error client.do in callStashDb", "error", err)
			return nil
		}
		defer resp.Body.Close()

		bodyBytes, _ := io.ReadAll(resp.Body)
		return bodyBytes
	}
	return callClient()
}
