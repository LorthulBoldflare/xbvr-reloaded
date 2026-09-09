package externalreference

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/url"
	"regexp"
	"strings"

	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"gorm.io/gorm"
)

func UpdateAllPerformerData(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.UpdateAllPerformerData")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Starting Updating Actor Details")
	db, _ := models.GetDB(ctx)

	var performers []models.ExternalReference

	db.Preload("XbvrLinks").
		Joins("JOIN external_reference_links erl on erl.external_reference_id = external_references.id").
		Where("external_references.external_source = 'stashdb performer'").
		Find(&performers)
		// join actors test image url/arr =''

	for _, performer := range performers {
		var data models.StashPerformer
		json.Unmarshal([]byte(performer.ExternalData), &data)

		if len(data.Images) > 0 {
			for _, actorLink := range performer.XbvrLinks {
				var actor models.Actor
				actor, _ = gorm.G[models.Actor](db).Where("id = ?", actorLink.InternalDbId).First(ctx)
				if actor.ImageUrl == "" || actor.ImageArr == "" {
					UpdateXbvrActor(ctx, data, actor.ID)

				}

			}
		}
	}
	tlog.InfoContext(ctx, "Updating Actor Images Completed")
}

// this applies rules for matching xbvr scenes to stashdb, it then check if any matched scenes can be used to match actors
func ApplySceneRules(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.ApplySceneRules")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Starting Scene Rule Matching")

	matchOnSceneUrl(ctx)
	config := models.BuildActorScraperRules(ctx)

	for sitename, configSite := range config.StashSceneMatching {
		for _, stashRules := range configSite {
			if len(stashRules.Rules) > 0 {
				if stashRules.StashId == "" {
					var ext models.ExternalReference
					ext.FindExternalId(ctx, "stashdb studio", sitename)
					stashRules.StashId = ext.ExternalId
				}
				matchSceneOnRules(ctx, sitename, stashRules)
			}
		}
	}

	checkMatchedScenes(ctx)
	tlog.InfoContext(ctx, "Scene Rule Matching Completed")
}

// if an unmatched scene has a trailing number try to match on the  xbvr scene_id for that studio
func matchOnSceneUrl(ctx context.Context) {

	ctx, span := XBVRTrace.Start(ctx, "externalreference.matchOnSceneUrl")

	defer span.End()

	db, _ := models.GetDB(ctx)

	var stashScenes []models.ExternalReference
	var unmatchedXbvrScenes []models.Scene

	db.Joins("Left JOIN external_reference_links erl on erl.external_reference_id = external_references.id").
		Where("external_references.external_source = ? and erl.internal_db_id is null", "stashdb scene").
		Find(&stashScenes)

	db.Joins("left join external_reference_links erl on erl.internal_db_id = scenes.id and external_source='stashdb scene'").
		Where("erl.id is null").
		Find(&unmatchedXbvrScenes)

	for _, stashScene := range stashScenes {
		var scene models.StashScene
		json.Unmarshal([]byte(stashScene.ExternalData), &scene)
		var xbvrId uint
		var xbvrSceneId string

		for _, unmatchedXbvrScene := range unmatchedXbvrScenes {
			stashId := strings.TrimPrefix(unmatchedXbvrScene.SceneID, "stash-")
			if stashId == stashScene.ExternalId {
				// xbvrLink := models.ExternalReferenceLink{InternalTable: "scenes", InternalDbId: scene.ID, InternalNameId: scene.SceneID,
				// 	ExternalReferenceID: stashScene.ID, ExternalSource: stashScene.ExternalSource, ExternalId: stashScene.ExternalId, MatchType: 20}
				//stashScene.XbvrLinks = append(stashScene.XbvrLinks, xbvrLink)
				//stashScene.Save(ctx)
				//var externalData models.StashScene
				//json.Unmarshal([]byte(stashScene.ExternalData), &externalData)
				//matchPerformerName(externalData, scene, 20)
				xbvrId = unmatchedXbvrScene.ID
				xbvrSceneId = unmatchedXbvrScene.SceneID
			}
		}

		// see if we can link to an xbvr scene based on the urls
		if xbvrId == 0 {
			for _, url := range scene.URLs {
				if url.Type == "STUDIO" {
					var xbvrScene models.Scene
					for _, scene := range unmatchedXbvrScenes {
						sceneurl := removeQueryFromURL(ctx, scene.SceneURL)
						tmpurl := removeQueryFromURL(ctx, url.URL)
						sceneurl = simplifyUrl(ctx, sceneurl)
						tmpurl = simplifyUrl(ctx, tmpurl)
						if strings.EqualFold(sceneurl, tmpurl) {
							xbvrScene = scene
						}
					}
					if xbvrScene.ID != 0 {
						xbvrId = xbvrScene.ID
						xbvrSceneId = xbvrScene.SceneID
					}
				}
			}
		}
		if xbvrId != 0 {
			var xbrLink []models.ExternalReferenceLink
			xbrLink = append(xbrLink, models.ExternalReferenceLink{InternalTable: "scenes", InternalDbId: xbvrId, InternalNameId: xbvrSceneId, ExternalSource: "stashdb scene", ExternalId: scene.ID, MatchType: 10})
			stashScene.XbvrLinks = xbrLink
			stashScene.AddUpdateWithId(ctx)
		}
	}
}
func removeQueryFromURL(ctx context.Context, rawURL string) string {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.removeQueryFromURL")
	defer span.End()
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}

	parsedURL.RawQuery = ""
	lastSlashIndex := strings.LastIndex(parsedURL.Path, "/")
	if lastSlashIndex == -1 {
		// No forward slash found, return the original input
		return parsedURL.Path
	}
	cleanedURL := parsedURL.String()
	return cleanedURL
}
func simplifyUrl(ctx context.Context, url string) string {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.simplifyUrl")
	defer span.End()
	return strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(url, "http://", ""), "https://", ""), "www.", ""), "/", ""), "-", ""), "_", "")
}

// if an unmatched scene has a trailing number try to match on the  xbvr scene_id for that studio
func matchSceneOnRules(ctx context.Context, sitename string, config models.StashSiteConfig) {

	ctx, span := XBVRTrace.Start(ctx, "externalreference.matchSceneOnRules")

	defer span.End()

	db, _ := models.GetDB(ctx)

	if config.StashId == "" {
		var ext models.ExternalReference
		ext.FindExternalId(ctx, "stashdb studios", sitename)
		site := config
		site.StashId = ext.ExternalId
		config = site
	}

	slog.InfoContext(ctx, "Matching on rules", "site", sitename, "stashdb_id", config.StashId)
	var stashScenes []models.ExternalReference
	stashId := config.StashId
	if stashId == "" {
		return
	}

	var xbrScenes []models.Scene
	xbrScenes, _ = gorm.G[models.Scene](db).Preload("Cast", nil).Where("scraper_id = ?", sitename).Find(ctx)

	db.Joins("Left JOIN external_reference_links erl on erl.external_reference_id = external_references.id").
		Where("external_references.external_source = ? and erl.internal_db_id is null and external_data like ?", "stashdb scene", "%"+stashId+"%").
		Find(&stashScenes)

	for _, stashScene := range stashScenes {
		var data models.StashScene
		json.Unmarshal([]byte(stashScene.ExternalData), &data)
	urlLoop:
		for _, rule := range config.Rules { // for each rule on this site
			var xbvrScene models.Scene
			switch rule.StashRule {
			case "", "url":
				for _, url := range data.URLs {
					if url.Type == "STUDIO" {
						re := regexp.MustCompile(rule.StashRule)
						match := re.FindStringSubmatch(url.URL)
						if match != nil {
							var extrefSite models.ExternalReference
							extrefSite, _ = gorm.G[models.ExternalReference](db).Where("external_source = ? AND external_id = ?", "stashdb studio", data.Studio.ID).First(ctx)
							if extrefSite.ID != 0 {
								switch rule.XbvrField {
								case "scene_id":
									for _, scene := range xbrScenes {
										if strings.HasSuffix(scene.SceneID, match[rule.StashMatchResultPosition]) {
											xbvrScene = scene
											break
										}
									}
								case "scene_url":
									for _, scene := range xbrScenes {
										if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(scene.SceneURL), "-", " "), "_", " "), strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(match[rule.StashMatchResultPosition]), "-", " "), "_", " ")) {
											xbvrScene = scene
											break
										}
									}
								default:
									slog.ErrorContext(ctx, "Unkown xbvr field", "field", rule.XbvrField)
								}
							}
						}
					}
				}
			case "title/date":
				for _, scene := range xbrScenes {
					if simplystring(ctx, data.Title) == simplystring(ctx, scene.Title) && data.Date == scene.ReleaseDateText {
						xbvrLink := models.ExternalReferenceLink{InternalTable: "scenes", InternalDbId: scene.ID, InternalNameId: scene.SceneID,
							ExternalReferenceID: stashScene.ID, ExternalSource: stashScene.ExternalSource, ExternalId: stashScene.ExternalId, MatchType: 20}
						stashScene.XbvrLinks = append(stashScene.XbvrLinks, xbvrLink)
						stashScene.Save(ctx)
						matchPerformerName(ctx, data, scene, 20)
						break urlLoop
					}
				}
			case "title":
				var match models.Scene
				matchCnt := 0
				for _, scene := range xbrScenes {
					if simplystring(ctx, data.Title) == simplystring(ctx, scene.Title) {
						match = scene
						matchCnt += 1
					}
				}
				//check only one match
				if matchCnt == 1 {
					xbvrScene = match
					break
				}
			case "studio_code":
				matchCnt := 0
				for _, scene := range xbrScenes {
					if data.Code != "" && strings.HasSuffix(scene.SceneID, "-"+data.Code) {
						xbvrScene = scene
						matchCnt += 1
					}
				}
			}

			if xbvrScene.ID != 0 {
				xbvrLink := models.ExternalReferenceLink{InternalTable: "scenes", InternalDbId: xbvrScene.ID, InternalNameId: xbvrScene.SceneID,
					ExternalReferenceID: stashScene.ID, ExternalSource: stashScene.ExternalSource, ExternalId: stashScene.ExternalId, MatchType: 20}
				stashScene.XbvrLinks = append(stashScene.XbvrLinks, xbvrLink)
				stashScene.Save(ctx)
				matchPerformerName(ctx, data, xbvrScene, 20)
				break urlLoop
			}

		}
	}
}

func simplystring(ctx context.Context, str string) string {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.simplystring")
	defer span.End()
	str = strings.TrimSpace(str)
	str = strings.ReplaceAll(str, " ", "")
	str = strings.ReplaceAll(str, ".", "")
	str = strings.ReplaceAll(str, ":", "")
	str = strings.ReplaceAll(str, "!", "")
	str = strings.ReplaceAll(str, "?", "")
	str = strings.ReplaceAll(str, ";", "")
	str = strings.ReplaceAll(str, ",", "")
	str = strings.ReplaceAll(str, "#", "")
	str = strings.ReplaceAll(str, " and ", "&")
	str = strings.ReplaceAll(str, "@", "")
	str = strings.ReplaceAll(str, "$", "")
	str = strings.ReplaceAll(str, "%", "")
	str = strings.ReplaceAll(str, "*", "")
	str = strings.ReplaceAll(str, "(", "")
	str = strings.ReplaceAll(str, ")", "")
	str = strings.ReplaceAll(str, "[", "")
	str = strings.ReplaceAll(str, "]", "")
	str = strings.ReplaceAll(str, "{", "")
	str = strings.ReplaceAll(str, "}", "")
	str = strings.ReplaceAll(str, "-", "")
	str = strings.ReplaceAll(str, "_", "")
	str = strings.ReplaceAll(str, "+", "")
	str = strings.ReplaceAll(str, "=", "")
	str = strings.ReplaceAll(str, "'", "")
	str = strings.ReplaceAll(str, `""`, "")
	str = strings.ReplaceAll(str, "`", "")
	str = strings.ReplaceAll(str, "’", "")
	return strings.ToLower(str)
}

// checks if scenes that have a match, can match the scenes performers
func checkMatchedScenes(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.checkMatchedScenes")
	defer span.End()
	db, _ := models.GetDB(ctx)
	var stashScenes []models.ExternalReference
	db.Joins("JOIN external_reference_links erl on erl.external_reference_id = external_references.id").
		Preload("XbvrLinks").
		Where("external_references.external_source = ?", "stashdb scene").
		Find(&stashScenes)

	for _, extref := range stashScenes {
		var scene models.StashScene
		err := json.Unmarshal([]byte(extref.ExternalData), &scene)
		if err != nil {
			slog.InfoContext(ctx, "checkMatchedScenes", "error", err, "scene_id", scene.ID, "title", scene.Title)
		}
		var xbvrScene models.Scene

		for _, link := range extref.XbvrLinks {
			xbvrScene, _ = gorm.G[models.Scene](db).Preload("Cast", nil).Where("id = ?", link.InternalDbId).First(ctx)
			if xbvrScene.ID != 0 {

				for _, performer := range scene.Performers {
					var ref models.ExternalReference
					ref, _ = gorm.G[models.ExternalReference](db).Preload("XbvrLinks", nil).Where("external_source = ? AND external_id = ?", "stashdb performer", performer.Performer.ID).First(ctx)
					if ref.ID == 0 {
						continue
					}
					var fullPerformer models.StashPerformer
					err := json.Unmarshal([]byte(ref.ExternalData), &fullPerformer)
					if err != nil {
						slog.InfoContext(ctx, "checkMatchedScenes", "error", err, "performer_id", fullPerformer.ID, "name", fullPerformer.Name)
					}

					// if len(ref.XbvrLinks) == 0 {
					for _, xbvrActor := range xbvrScene.Cast {
						if strings.EqualFold(strings.TrimSpace(simplifyName(ctx, xbvrActor.Name)), strings.TrimSpace(simplifyName(ctx, performer.Performer.Name))) ||
							strings.EqualFold(strings.TrimSpace(simplifyName(ctx, xbvrActor.Name)), strings.TrimSpace(simplifyName(ctx, performer.As))) {
							// check if actor already matched
							exists := false
							for _, link := range ref.XbvrLinks {
								if link.InternalDbId == xbvrActor.ID {
									exists = true
								}
							}
							if !exists {
								xbrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: xbvrActor.ID, InternalNameId: xbvrActor.Name,
									ExternalReferenceID: ref.ID, ExternalSource: ref.ExternalSource, ExternalId: ref.ExternalId, MatchType: link.MatchType}
								ref.XbvrLinks = append(ref.XbvrLinks, xbrLink)
								ref.AddUpdateWithId(ctx)
								UpdateXbvrActor(ctx, fullPerformer, xbvrActor.ID)
							}
						}
					}
				}
			}
		}
	}
}

// updates an xbvr actor with data from a match stashdb actor
func UpdateXbvrActor(ctx context.Context, performer models.StashPerformer, xbvrActorID uint) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.UpdateXbvrActor")
	defer span.End()
	db, _ := models.GetDB(ctx)

	changed := false
	actor := models.Actor{ID: xbvrActorID}
	actor, err := gorm.G[models.Actor](db).Where("id = ?", xbvrActorID).First(ctx)
	if err != nil {
		return
	}

	if len(performer.Images) > 0 {
		if actor.ImageUrl != performer.Images[0].URL && !actor.CheckForSetImage(ctx) {
			changed = true
			actor.ImageUrl = performer.Images[0].URL
		}
	}
	for _, alias := range performer.Aliases {
		changed = actor.AddToAliases(ctx, alias) || changed
	}
	if !strings.EqualFold(actor.Name, performer.Name) {
		changed = actor.AddToAliases(ctx, performer.Name) || changed
	}

	changed = CheckAndSetStringActorField(ctx, &actor.Gender, "gender", performer.Gender, actor.ID) || changed
	changed = CheckAndSetDateActorField(ctx, &actor.BirthDate, "birth_date", performer.BirthDate, actor.ID) || changed
	changed = CheckAndSetStringActorField(ctx, &actor.Nationality, "nationality", performer.Country, actor.ID) || changed
	changed = CheckAndSetStringActorField(ctx, &actor.Ethnicity, "ethnicity", performer.Ethnicity, actor.ID) || changed
	changed = CheckAndSetIntActorField(ctx, &actor.Height, "height", performer.Height, actor.ID) || changed
	changed = CheckAndSetStringActorField(ctx, &actor.EyeColor, "eye_color", performer.EyeColor, actor.ID) || changed
	changed = CheckAndSetStringActorField(ctx, &actor.HairColor, "eye_color", performer.HairColor, actor.ID) || changed
	changed = CheckAndSetStringActorField(ctx, &actor.CupSize, "cup_size", performer.CupSize, actor.ID) || changed
	changed = CheckAndSetIntActorField(ctx, &actor.BandSize, "band_size", int(math.Round(float64(performer.BandSize)*2.54)), actor.ID) || changed
	changed = CheckAndSetIntActorField(ctx, &actor.HipSize, "hip_size", int(math.Round(float64(performer.HipSize)*2.54)), actor.ID) || changed
	changed = CheckAndSetIntActorField(ctx, &actor.WaistSize, "waist_size", int(math.Round(float64(performer.WaistSize)*2.54)), actor.ID) || changed
	changed = CheckAndSetStringActorField(ctx, &actor.BreastType, "breast_type", performer.BreastType, actor.ID) || changed
	changed = CheckAndSetIntActorField(ctx, &actor.StartYear, "start_year", performer.CareerStartYear, actor.ID) || changed
	changed = CheckAndSetIntActorField(ctx, &actor.EndYear, "end_year", performer.CareerEndYear, actor.ID) || changed

	for _, tattoo := range performer.Tattoos {
		tattooString := convertBodyModToString(ctx, tattoo)
		if !actor.CheckForUserDeletes(ctx, "tattoos", tattooString) {
			changed = actor.AddToTattoos(ctx, tattooString) || changed
		}
	}
	for _, piercing := range performer.Piercings {
		piercingString := convertBodyModToString(ctx, piercing)
		if !actor.CheckForUserDeletes(ctx, "piercings", piercingString) {
			changed = actor.AddToPiercings(ctx, piercingString) || changed
		}
	}
	for _, img := range performer.Images {
		if !actor.CheckForUserDeletes(ctx, "image_arr", img.URL) {
			changed = actor.AddToImageArray(ctx, img.URL) || changed
		}
	}
	for _, url := range performer.URLs {
		if !actor.CheckForUserDeletes(ctx, "urls", url.URL) {
			changed = actor.AddToActorUrlArray(ctx, models.ActorLink{Url: url.URL, Type: ""}) || changed
		}
	}
	if changed {
		actor.Save(ctx)
	}
}

func convertBodyModToString(ctx context.Context, bodyMod models.StashBodyModification) string {

	ctx, span := XBVRTrace.Start(ctx, "externalreference.convertBodyModToString")

	defer span.End()

	newMod := ""
	if bodyMod.Location != "" {
		newMod = bodyMod.Location
	}
	if bodyMod.Description != "" {
		if newMod != "" {
			newMod += " "
		}
		newMod += bodyMod.Description
	}
	return newMod
}

func matchPerformerName(ctx context.Context, scene models.StashScene, xbvrScene models.Scene, matchLevl int) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.matchPerformerName")
	defer span.End()
	db, _ := models.GetDB(ctx)

	for _, performer := range scene.Performers {
		var ref models.ExternalReference
		ref, _ = gorm.G[models.ExternalReference](db).Preload("XbvrLinks", nil).Where("external_source = ? AND external_id = ?", "stashdb performer", performer.Performer.ID).First(ctx)

		if ref.ID != 0 && len(ref.XbvrLinks) == 0 {
			for _, xbvrActor := range xbvrScene.Cast {
				if strings.EqualFold(strings.TrimSpace(simplifyName(ctx, xbvrActor.Name)), strings.TrimSpace(simplifyName(ctx, performer.Performer.Name))) {
					xbvrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: xbvrActor.ID, InternalNameId: xbvrActor.Name, MatchType: matchLevl,
						ExternalReferenceID: ref.ID, ExternalSource: ref.ExternalSource, ExternalId: ref.ExternalId}
					ref.XbvrLinks = append(ref.XbvrLinks, xbvrLink)
					ref.AddUpdateWithId(ctx)
					var data models.StashPerformer
					json.Unmarshal([]byte(ref.ExternalData), &data)
					UpdateXbvrActor(ctx, data, xbvrActor.ID)

					actor := models.Actor{ID: xbvrActor.ID}
					actor, _ = gorm.G[models.Actor](db).Where("id = ?", xbvrActor.ID).First(ctx)
					if actor.ImageUrl == "" {
						var data models.StashPerformer
						json.Unmarshal([]byte(ref.ExternalData), &data)
						if len(data.Images) > 0 {
							actor.ImageUrl = data.Images[0].URL
							actor.Save(ctx)
						}
					}
				}
			}
		}
	}

}

func simplifyName(ctx context.Context, name string) string {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.simplifyName")
	defer span.End()
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, " ", "")
	name = strings.ReplaceAll(name, ".", "")
	return strings.ReplaceAll(name, "-", "")
}

// tries to match from stash to xbvr using the aka or aliases from stash
func MatchAkaPerformers(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.MatchAkaPerformers")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Starting Match on Actor Aka/Aliases")
	db, _ := models.GetDB(ctx)

	type AkaList struct {
		ActorId           string
		AkaName           string
		SceneInternalDbId int
		Aliases           string
	}
	var akaList []AkaList

	var sqlcmd string

	// find performers, that are unmatched, get their scenes, cross join with their aliases
	switch db.Dialector.Name() {
	case "mysql":
		sqlcmd = `
		select trim('"' from json_extract(value, '$.Performer.id')) as actor_id, trim('"' from json_extract(value, '$.As')) as aka_name, erl_s.internal_db_id scene_internal_db_id, json_extract(value, '$.Performer.aliases') as aliases
		FROM external_references er_p
		left join external_reference_links erl_p on erl_p.external_reference_id = er_p.id
		JOIN external_references er_s on er_s.external_data like CONCAT('%', er_p.external_id, '%') 
		join external_reference_links erl_s on erl_s.external_reference_id = er_s.id
		JOIN JSON_TABLE(er_s.external_data , '$.performers[*]' COLUMNS(value JSON PATH '$' )) u
		where er_p.external_source ='stashdb performer' and erl_p.internal_db_id is null
		`
	case "sqlite":
		sqlcmd = `
		select json_extract(value, '$.Performer.id') as actor_id, json_extract(value, '$.As') as aka_name, erl_s.internal_db_id scene_internal_db_id,  json_extract(value, '$.Performer.aliases') as aliases
		from external_references er_p  
		left join external_reference_links erl_p on erl_p.external_reference_id = er_p.id
		join external_references er_s on er_s.external_data like '%' || er_p.external_id || '%'
		join external_reference_links erl_s on erl_s.external_reference_id = er_s.id
		Cross Join json_each(json_extract(er_s.external_data, '$.performers')) j
		where er_p.external_source ='stashdb performer' and erl_p.internal_db_id is null
		`
	}
	db.Raw(sqlcmd).Scan(&akaList)

	for _, aka := range akaList {
		var scene models.Scene

		scene, _ = gorm.G[models.Scene](db).Preload("Cast", nil).Where("id = ?", uint(aka.SceneInternalDbId)).First(ctx)

		for _, actor := range scene.Cast {
			var extref models.ExternalReference
			if strings.EqualFold(strings.TrimSpace(simplifyName(ctx, actor.Name)), strings.TrimSpace(simplifyName(ctx, aka.AkaName))) {
				extref.FindExternalId(ctx, "stashdb performer", aka.ActorId)
				if extref.ID != 0 && len(extref.XbvrLinks) == 0 {
					xbvrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: actor.ID, InternalNameId: actor.Name, MatchType: 30,
						ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId}
					extref.XbvrLinks = append(extref.XbvrLinks, xbvrLink)
					extref.Save(ctx)
					var data models.StashPerformer
					json.Unmarshal([]byte(extref.ExternalData), &data)
					UpdateXbvrActor(ctx, data, actor.ID)
				}
			}
			if len(extref.XbvrLinks) == 0 {
				var aliases []string
				json.Unmarshal([]byte(aka.Aliases), &aliases)
				for _, alias := range aliases {
					if len(extref.XbvrLinks) == 0 && strings.EqualFold(strings.TrimSpace(simplifyName(ctx, actor.Name)), strings.TrimSpace(simplifyName(ctx, alias))) {
						extref.FindExternalId(ctx, "stashdb performer", aka.ActorId)
						if extref.ID != 0 && len(extref.XbvrLinks) == 0 {
							xbvrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: actor.ID, InternalNameId: actor.Name, MatchType: 30,
								ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId}
							extref.XbvrLinks = append(extref.XbvrLinks, xbvrLink)
							extref.Save(ctx)
							var data models.StashPerformer
							json.Unmarshal([]byte(extref.ExternalData), &data)
							UpdateXbvrActor(ctx, data, actor.ID)

						}
					}
				}
			}
		}
	}
	ReverseMatch(ctx)
	LinkOnXbvrAkaGroups(ctx)
	// reapply edits in case manual change if match_cycle
	tlog.InfoContext(ctx, "Match on Actor Aka/Aliases completed")
}

// we match from an xbvr back to stash for cases where the Stash actor name or aka used is different to the xbvr actor name
// if the scene was matched, then we can check the stash actors aliases for a match
func ReverseMatch(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.ReverseMatch")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Starting actor match from XBVR to Stashdb")
	db, _ := models.GetDB(ctx)
	var unmatchedActors []models.Actor
	var externalScenes []models.ExternalReference

	// get a list of unmatch xbvr actors
	db.Table("actors").Joins("LEFT JOIN external_reference_links erl on erl.internal_db_id =actors.id and erl.external_source ='stashdb performer'").Where("erl.internal_db_id is null").Find(&unmatchedActors)

	for _, actor := range unmatchedActors {
		// find scenes for the actor that have been matched
		db.Table("scene_cast").
			Joins("JOIN external_reference_links erl on erl.internal_db_id = scene_cast.scene_id and erl.external_source = 'stashdb scene'").
			Joins("JOIN external_references er on er.id =erl.external_reference_id").
			Select("er.*").
			Where("actor_id = ?", actor.ID).
			Find(&externalScenes)
	sceneLoop:
		for _, stashScene := range externalScenes {
			var stashSceneData models.StashScene
			json.Unmarshal([]byte(stashScene.ExternalData), &stashSceneData)
			for _, performance := range stashSceneData.Performers {
				if strings.EqualFold(strings.TrimSpace(simplifyName(ctx, actor.Name)), strings.TrimSpace(simplifyName(ctx, performance.As))) {
					var extref models.ExternalReference
					extref.FindExternalId(ctx, "stashdb performer", performance.Performer.ID)
					if extref.ID != 0 {
						xbvrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: actor.ID, InternalNameId: actor.Name, MatchType: 40,
							ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId}
						extref.XbvrLinks = append(extref.XbvrLinks, xbvrLink)
						extref.Save(ctx)
						var data models.StashPerformer
						json.Unmarshal([]byte(extref.ExternalData), &data)
						UpdateXbvrActor(ctx, data, actor.ID)

					} else {
						slog.InfoContext(ctx, "match no actor")
					}
					break sceneLoop
				}
				for _, alias := range performance.Performer.Aliases {
					if strings.EqualFold(strings.TrimSpace(simplifyName(ctx, actor.Name)), strings.TrimSpace(simplifyName(ctx, alias))) {
						var extref models.ExternalReference
						extref.FindExternalId(ctx, "stashdb performer", performance.Performer.ID)
						if extref.ID != 0 {
							xbvrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: actor.ID, InternalNameId: actor.Name, MatchType: 40,
								ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId}
							extref.XbvrLinks = append(extref.XbvrLinks, xbvrLink)
							extref.Save(ctx)
							var data models.StashPerformer
							json.Unmarshal([]byte(extref.ExternalData), &data)
							UpdateXbvrActor(ctx, data, actor.ID)
						} else {
							var data models.StashPerformer
							json.Unmarshal([]byte(extref.ExternalData), &data)
							UpdateXbvrActor(ctx, data, actor.ID)
						}
						break sceneLoop
					}
				}
			}

		}
	}
	tlog.InfoContext(ctx, "Reverse actor match from XBVR to Stashdb completed")
}

// links an aka group Actor in xbvr to stashdb, based on any links to stashdb by actors in the group
// it then adds links for other actors in the group that don't have links
func LinkOnXbvrAkaGroups(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.LinkOnXbvrAkaGroups")
	defer span.End()
	slog.InfoContext(ctx, "LinkActors based on XBR Aka Groups")
	db, _ := models.GetDB(ctx)

	// Link Aka group actors
	var unlinkedAkaActors []models.Actor
	unlinkedAkaActors, _ = gorm.G[models.Actor](db).Where("name like 'aka:%' and IFNULL(image_url, '') = ''").Find(ctx)
	for _, akaActor := range unlinkedAkaActors {
		var akaGroup models.Aka
		db.Preload("Akas").
			Where("aka_actor_id = ?", akaActor.ID).
			First(&akaGroup)

		for _, actor := range akaGroup.Akas {
			var extref models.ExternalReference
			db.
				Table("external_reference_links").
				Joins("JOIN external_references on external_references.id = external_reference_links.external_reference_id").
				Preload("XbvrLinks").
				Where("internal_db_id = ? and external_reference_links.external_source='stashdb performer'", actor.ID).
				Select("external_references.*").
				First(&extref)
			if extref.ID != 0 {
				var data models.StashPerformer
				json.Unmarshal([]byte(extref.ExternalData), &data)
				xbrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: akaActor.ID, InternalNameId: akaActor.Name,
					ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId, MatchType: 60}
				extref.XbvrLinks = append(extref.XbvrLinks, xbrLink)
				extref.Save(ctx)
				UpdateXbvrActor(ctx, data, akaActor.ID)
				break
			}
		}
	}

	// Link unlinked actors in aka group
	var akaGroup []models.Aka
	db.Preload("Akas").
		Joins("JOIN external_reference_links on external_reference_links.internal_db_id = akas.aka_actor_id and external_reference_links.external_source='stashdb performer'").
		Find(&akaGroup)
	for _, akaActor := range akaGroup {
		var akaActorRef models.ExternalReference
		db.Table("external_reference_links").
			Preload("XbvrLinks").
			Joins("JOIN external_references on external_references.id = external_reference_links.external_reference_id").
			Where("internal_db_id = ? and external_reference_links.external_source='stashdb performer'", akaActor.AkaActorId).
			Select("external_references.*").
			First(&akaActorRef)
		var akaActorStashPerformer models.StashPerformer
		json.Unmarshal([]byte(akaActorRef.ExternalData), &akaActorStashPerformer)

		for _, actor := range akaActor.Akas {
			var extref models.ExternalReference
			db.Table("external_reference_links").
				Joins("JOIN external_references on external_references.id = external_reference_links.external_reference_id").
				Where("internal_db_id = ? and external_reference_links.external_source='stashdb performer'", actor.ID).
				Select("external_references.*").
				First(&extref)
			if extref.ID == 0 {
				xbrLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: actor.ID, InternalNameId: actor.Name,
					ExternalReferenceID: akaActorRef.ID, ExternalSource: akaActorRef.ExternalSource, ExternalId: akaActorRef.ExternalId, MatchType: 70}
				akaActorRef.XbvrLinks = append(akaActorRef.XbvrLinks, xbrLink)
				akaActorRef.Save(ctx)
				UpdateXbvrActor(ctx, akaActorStashPerformer, actor.ID)
			}

		}
	}
}
