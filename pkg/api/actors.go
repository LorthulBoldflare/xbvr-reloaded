package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/scrape"
	"gorm.io/gorm"
)

type ResponseGetActors struct {
	Results int            `json:"results"`
	Scenes  []models.Actor `json:"actors"`
}

type ActorResource struct{}

func (i ActorResource) WebService() *restful.WebService {
	tags := []string{"Actor"}

	ws := new(restful.WebService)

	ws.Path("/api/actor").
		Consumes(restful.MIME_JSON).
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("/filters").To(i.getFilters).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetFilters{}))

	ws.Route(ws.POST("/list").To(i.getActors).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetActors{}))

	ws.Route(ws.POST("/rate/{actor-id}").To(i.rateActor).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))

	ws.Route(ws.POST("/toggle").To(i.toggleList).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetActors{}))

	ws.Route(ws.GET("/{actor-id}").To(i.getActor).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))

	ws.Route(ws.POST("/edit/{id}").To(i.editActor).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))

	ws.Route(ws.DELETE("/delete/{id}").To(i.deleteActor).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))

	ws.Route(ws.POST("/setimage").To(i.setActorImage).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))
	ws.Route(ws.DELETE("/delimage").To(i.deleteActorImage).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))

	ws.Route(ws.GET("/countrylist").To(i.getCountryList).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.CountryDetails{}))

	ws.Route(ws.GET("/akas/{actor-id}").To(i.getActorAkas).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Actor{}))

	ws.Route(ws.GET("/colleagues/{actor-id}").To(i.getActorColleagues).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes([]models.Actor{}))

	ws.Route(ws.GET("/extrefs/{actor-id}").To(i.getActorExtRefs).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.ExternalReferenceLink{}))

	ws.Route(ws.POST("/edit_extrefs/{id}").To(i.editActorExtRefs).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.ExternalReferenceLink{}))
	return ws
}

func (i ActorResource) getFilters(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getFilters")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var actors []models.Actor
	actors, _ = gorm.G[models.Actor](db).Order("name").Find(ctx)

	var outCast []string
	for _, actor := range actors {
		outCast = append(outCast, actor.Name)
	}

	var sites []models.Site
	sites, _ = gorm.G[models.Site](db).Order("name").Find(ctx)
	var outSites []string
	for _, site := range sites {
		outSites = append(outSites, site.Name)
	}
	// supported attributes
	var outAttributes []string
	outAttributes = append(outAttributes, "Is Favourite")
	outAttributes = append(outAttributes, "In Watchlist")
	outAttributes = append(outAttributes, "Has Rating")
	outAttributes = append(outAttributes, "Rating 0")
	outAttributes = append(outAttributes, "Rating .5")
	outAttributes = append(outAttributes, "Rating 1")
	outAttributes = append(outAttributes, "Rating 1.5")
	outAttributes = append(outAttributes, "Rating 2")
	outAttributes = append(outAttributes, "Rating 2.5")
	outAttributes = append(outAttributes, "Rating 3")
	outAttributes = append(outAttributes, "Rating 3.5")
	outAttributes = append(outAttributes, "Rating 4")
	outAttributes = append(outAttributes, "Rating 4.5")
	outAttributes = append(outAttributes, "Rating 5")
	outAttributes = append(outAttributes, "Has Stashdb Link")
	outAttributes = append(outAttributes, "SLR Scraper")
	outAttributes = append(outAttributes, "VRPorn Scraper")
	outAttributes = append(outAttributes, "Has Tattoo")
	outAttributes = append(outAttributes, "Has Piercing")
	outAttributes = append(outAttributes, "Aka Group")
	outAttributes = append(outAttributes, "Possible Aka")
	outAttributes = append(outAttributes, "In An Aka Group")
	outAttributes = append(outAttributes, "Multiple Stashdb Links")
	outAttributes = append(outAttributes, "Has Image")

	type Results struct {
		Result string
	}
	var results []Results
	db.Table("actors").
		Where("cup_size <> ''").
		Select("distinct cup_size as result").
		Order("cup_size").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Cup Size "+r.Result)
	}
	outAttributes = append(outAttributes, "No Cup Size")

	db.Table("actors").
		Where("IFNULL(hair_color,'') <> ''").
		Select("distinct hair_color as result").
		Order("hair_color").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Hair Color "+r.Result)
	}
	db.Table("actors").
		Where("IFNULL(eye_color,'') <> ''").
		Select("distinct eye_color as result").
		Order("eye_color").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Eye Color "+r.Result)
	}
	db.Table("actors").
		Where("IFNULL(nationality,'') <> ''").
		Select("distinct nationality as result").
		Order("nationality").
		Find(&results)
	countries := models.GetCountryList(ctx)
	for _, r := range results {
		countryName := r.Result
		for _, c := range countries {
			if c.Code == r.Result {
				countryName = c.Name
			}
		}
		outAttributes = append(outAttributes, "Nationality "+countryName)
	}

	db.Table("actors").
		Where("IFNULL(ethnicity,'') <> ''").
		Select("distinct ethnicity as result").
		Order("ethnicity").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Ethnicity "+r.Result)
	}

	db.Table("actors").
		Where("IFNULL(breast_type,'') <> ''").
		Select("distinct breast_type as result").
		Order("breast_type").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Breast Type "+r.Result)
	}

	db.Table("actors").
		Where("IFNULL(gender,'') <> ''").
		Select("distinct gender as result").
		Order("gender").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Gender "+r.Result)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, ResponseGetActorFilters{
		Attributes: outAttributes,
		Cast:       outCast,
		Sites:      outSites,
	})
}

func (i ActorResource) getActor(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getActor")
	defer span.End()
	var actor models.Actor

	if strings.Contains(req.PathParameter("actor-id"), "-") {
		actor.GetIfExist(ctx, req.PathParameter("actor-id"))
	} else {
		id, err := strconv.Atoi(req.PathParameter("actor-id"))
		if err != nil {
			slog.ErrorContext(ctx, "Error", "error", err)
			return
		}
		_ = actor.GetIfExistByPKWithSceneAvg(ctx, uint(id))
	}

	resp.WriteHeaderAndEntity(http.StatusOK, actor)
}

func (i ActorResource) getActors(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getActors")
	defer span.End()
	var r models.RequestActorList
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	out := models.QueryActors(ctx, r, true)
	resp.WriteHeaderAndEntity(http.StatusOK, out)
}

func (i ActorResource) rateActor(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.rateActor")
	defer span.End()
	actorId, err := strconv.Atoi(req.PathParameter("actor-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var r RequestSetActorRating
	err = req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var actor models.Actor
	db, _ := models.GetDB(ctx)
	actor, err = gorm.G[models.Actor](db).Where("id = ?", uint(actorId)).First(ctx)
	if err == nil {
		actor.StarRating = r.Rating
		actor.Save(ctx)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, actor)
}

type RequestToggleActorList struct {
	ActorID uint   `json:"actor_id"`
	List    string `json:"list"`
}
type RequestSetActorImage struct {
	ActorID uint   `json:"actor_id"`
	Url     string `json:"url"`
}

type RequestSetActorRating struct {
	Rating float64 `json:"rating"`
}

type RequestEditActorDetails struct {
	Name         string    `json:"name"`
	ImageArr     string    `json:"image_arr"`
	BirthDate    time.Time `json:"birth_date"`
	Nationality  string    `json:"nationality"`
	Ethnicity    string    `json:"ethnicity"`
	EyeColor     string    `json:"eye_color"`
	HairColor    string    `json:"hair_color"`
	Height       int       `json:"height"`
	Weight       int       `json:"weight"`
	CupSize      string    `json:"cup_size"`
	Measurements string    `json:"measurements"`
	BandSize     int       `json:"band_size"`
	WaistSize    int       `json:"waist_size"`
	HipSize      int       `json:"hip_size"`
	BreastType   string    `json:"breast_type"`
	StartYear    int       `json:"start_year"`
	EndYear      int       `json:"end_year"`
	Tattoos      string    `json:"tattoos"`
	Piercings    string    `json:"piercings"`

	Biography string `json:"biography"`
	Aliases   string `json:"aliases"`
	Gender    string `json:"gender"`
	URLs      string `json:"urls"`
}

type RequestEditActorExtRefs struct {
	URLs []string
}

type ResponseGetActorFilters struct {
	Cast       []string `json:"cast"`
	Sites      []string `json:"sites"`
	Attributes []string `json:"attributes"`
}

func (i ActorResource) toggleList(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.toggleList")
	defer span.End()
	var r RequestToggleActorList
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.ActorID == 0 && r.List == "" {
		return
	}

	var actor models.Actor
	err = actor.GetIfExistByPK(ctx, r.ActorID)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	switch r.List {
	case "watchlist":
		actor.Watchlist = !actor.Watchlist
	case "favourite":
		actor.Favourite = !actor.Favourite
		// case "needs_update":
		// 	actor.NeedsUpdate = !actor.NeedsUpdate
		// case "is_hidden":
		// 	actor.IsHidden = !actor.IsHidden
	}
	actor.Save(ctx)
}

func (i ActorResource) editActor(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.editActor")
	defer span.End()
	name, err := strconv.Atoi(req.PathParameter("id"))
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var r RequestEditActorDetails
	err = req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var actor models.Actor
	err = actor.GetIfExistByPK(ctx, uint(name))
	if err != nil {
		resp.WriteHeaderAndEntity(http.StatusOK, nil)
		return
	}

	if len(r.Nationality) > 2 {
		countryList := models.GetCountryList(ctx)
		for _, country := range countryList {
			if country.Name == r.Nationality {
				r.Nationality = country.Code
				break
			}
		}
	}
	checkDateFieldChanged(ctx, "birth_date", &r.BirthDate, &actor.BirthDate, actor.ID)
	checkStringFieldChanged(ctx, "nationality", &r.Nationality, &actor.Nationality, actor.ID)
	checkStringFieldChanged(ctx, "ethnicity", &r.Ethnicity, &actor.Ethnicity, actor.ID)
	checkStringArrayChanged(ctx, "image_arr", &r.ImageArr, &actor.ImageArr, actor.ID)
	checkStringFieldChanged(ctx, "eye_color", &r.EyeColor, &actor.EyeColor, actor.ID)
	checkStringFieldChanged(ctx, "hair_color", &r.HairColor, &actor.HairColor, actor.ID)
	checkIntFieldChanged(ctx, "height", &r.Height, &actor.Height, actor.ID)
	checkIntFieldChanged(ctx, "weight", &r.Weight, &actor.Weight, actor.ID)

	re := regexp.MustCompile(`(?m)(^(\d{2})?([A-Za-z]{0,2})-(\d{2})?-(\d{2}$)?)|^[A-Z]{0,2}$`)
	match := re.FindStringSubmatch(r.Measurements)
	switch len(match) {
	case 1:
		r.CupSize = match[0]
	case 6:
		r.BandSize, _ = strconv.Atoi(match[2])
		r.CupSize = match[3]
		r.WaistSize, _ = strconv.Atoi(match[4])
		r.HipSize, _ = strconv.Atoi(match[5])
	}
	r.BandSize = r.BandSize * 254 / 100
	r.WaistSize = r.WaistSize * 254 / 100
	r.HipSize = r.HipSize * 254 / 100

	checkIntFieldChanged(ctx, "band_size", &r.BandSize, &actor.BandSize, actor.ID)
	checkStringFieldChanged(ctx, "cup_size", &r.CupSize, &actor.CupSize, actor.ID)
	checkIntFieldChanged(ctx, "waist_size", &r.WaistSize, &actor.WaistSize, actor.ID)
	checkIntFieldChanged(ctx, "hip_size", &r.HipSize, &actor.HipSize, actor.ID)
	checkStringFieldChanged(ctx, "breast_type", &r.BreastType, &actor.BreastType, actor.ID)
	checkIntFieldChanged(ctx, "start_year", &r.StartYear, &actor.StartYear, actor.ID)
	checkIntFieldChanged(ctx, "end_year", &r.EndYear, &actor.EndYear, actor.ID)
	checkStringArrayChanged(ctx, "tattoos", &r.Tattoos, &actor.Tattoos, actor.ID)
	checkStringArrayChanged(ctx, "piercings", &r.Piercings, &actor.Piercings, actor.ID)
	checkStringFieldChanged(ctx, "biography", &r.Biography, &actor.Biography, actor.ID)
	checkStringArrayChanged(ctx, "aliases", &r.Aliases, &actor.Aliases, actor.ID)
	checkStringArrayChanged(ctx, "urls", &r.URLs, &actor.URLs, actor.ID)

	actor.Save(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, actor)
}

func (i ActorResource) deleteActor(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.deleteActor")
	defer span.End()
	id, err := strconv.Atoi(req.PathParameter("id"))
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var actor models.Actor
	db, _ := models.GetDB(ctx)

	db.Exec(`delete from actor_akas where actor_id=?`, id)
	gorm.G[models.ActionActor](db).Where("actor_id = ?", uint(id)).Delete(ctx)
	gorm.G[models.ExternalReferenceLink](db).Where("internal_table = 'actors' and internal_db_id = ?", uint(id)).Delete(ctx)
	gorm.G[models.Actor](db).Where("id = ?", uint(id)).Delete(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, actor)
}

func checkStringFieldChanged(ctx context.Context, field_name string, newValue *string, actorField *string, actorId uint) {
	ctx, span := XBVRTrace.Start(ctx, "api.checkStringFieldChanged")
	defer span.End()
	if *actorField != *newValue {
		*actorField = *newValue
		models.AddActionActor(ctx, actorId, "edit_actor", "edit", field_name, *newValue)
	}
}
func checkIntFieldChanged(ctx context.Context, field_name string, newValue *int, actorField *int, actorId uint) {
	ctx, span := XBVRTrace.Start(ctx, "api.checkIntFieldChanged")
	defer span.End()
	if *actorField != *newValue {
		*actorField = *newValue
		models.AddActionActor(ctx, actorId, "edit_actor", "edit", field_name, strconv.Itoa(*newValue))
	}
}
func checkDateFieldChanged(ctx context.Context, field_name string, newValue *time.Time, actorField *time.Time, actorId uint) {
	ctx, span := XBVRTrace.Start(ctx, "api.checkDateFieldChanged")
	defer span.End()
	if *actorField != *newValue {
		*actorField = *newValue
		dt := *newValue
		models.AddActionActor(ctx, actorId, "edit_actor", "edit", field_name, dt.Format("2006-01-02"))
	}
}
func checkStringArrayChanged(ctx context.Context, field_name string, newValue *string, actorField *string, actorId uint) {
	ctx, span := XBVRTrace.Start(ctx, "api.checkStringArrayChanged")
	defer span.End()
	if *actorField != *newValue {
		var actorArray []string
		var newArray []string
		json.Unmarshal([]byte(*newValue), &newArray)
		json.Unmarshal([]byte(*actorField), &actorArray)
		for _, actorField := range actorArray {
			exists := false
			for _, newField := range newArray {
				if newField == actorField {
					exists = true
				}
			}
			if !exists {
				models.AddActionActor(ctx, actorId, "edit_actor", "delete", field_name, actorField)
			}
		}
		for _, newField := range newArray {
			exists := false
			for _, actorField := range actorArray {
				if newField == actorField {
					exists = true
				}
			}
			if !exists {
				models.AddActionActor(ctx, actorId, "edit_actor", "add", field_name, newField)
			}
		}

		*actorField = *newValue
	}
}

func (i ActorResource) setActorImage(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.setActorImage")
	defer span.End()
	var r RequestSetActorImage
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.ActorID == 0 || r.Url == "" {
		return
	}

	var actor models.Actor
	err = actor.GetIfExistByPKWithSceneAvg(ctx, r.ActorID)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}
	actor.ImageUrl = r.Url
	actor.AddToImageArray(ctx, r.Url)
	actor.Save(ctx)

	aa := models.ActionActor{ActorID: actor.ID, ActionType: "setimage", Source: "edit_actor", ChangedColumn: "image_url", NewValue: actor.ImageUrl}
	aa.Save(ctx)
	resp.WriteHeaderAndEntity(http.StatusOK, actor)
}

func (i ActorResource) deleteActorImage(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.deleteActorImage")
	defer span.End()
	var r RequestSetActorImage
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.ActorID == 0 || r.Url == "" {
		return
	}

	var actor models.Actor
	err = actor.GetIfExistByPKWithSceneAvg(ctx, r.ActorID)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}
	var currentImages []string
	var newImages []string
	if actor.ImageArr == "" {
		return
	}
	json.Unmarshal([]byte(actor.ImageArr), &currentImages)
	for _, img := range currentImages {
		if img != r.Url {
			newImages = append(newImages, img)
		}
	}

	// check if we are deleting our main image
	if actor.ImageUrl == r.Url {
		if len(newImages) == 0 {
			actor.ImageUrl = ""
		} else {
			actor.ImageUrl = newImages[0]
		}
	}

	jsonarray, _ := json.Marshal(newImages)
	actor.ImageArr = string(jsonarray)
	if actor.ImageArr == "null" {
		actor.ImageArr = "[]"
	}
	actor.Save(ctx)

	aa := models.ActionActor{ActorID: actor.ID, ActionType: "delete", Source: "edit_actor", ChangedColumn: "image_arr", NewValue: r.Url}
	aa.Save(ctx)
	resp.WriteHeaderAndEntity(http.StatusOK, actor)
}

func (i ActorResource) getCountryList(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getCountryList")
	defer span.End()
	resp.WriteHeaderAndEntity(http.StatusOK, models.GetCountryList(ctx))
}

type AkaResponse struct {
	AkaGroups    []models.Actor `json:"aka_groups"`
	Actors       []models.Actor `json:"actors"`
	PossibleAkas []models.Actor `json:"possible_akas"`
}

func (i ActorResource) getActorAkas(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getActorAkas")
	defer span.End()
	var actor models.Actor
	db, _ := models.GetDB(ctx)

	var akaresp AkaResponse
	actor_id, _ := strconv.ParseUint(req.PathParameter("actor-id"), 10, 32)
	got, _ := gorm.G[models.Actor](db).Preload("AkaGroups", nil).Where("id = ?", actor_id).First(ctx)
	actor = got

	// collect actor IDs first, then batch-load with full preloads instead of
	// re-reading each actor one query at a time
	var groupIDs, actorIDs []uint
	if strings.HasPrefix(actor.Name, "aka:") {
		var akagrp models.Aka
		akagrpGot, _ := gorm.G[models.Aka](db).Preload("Akas", nil).Preload("AkaActor", nil).Where("aka_actor_id = ? ", actor.ID).First(ctx)
		akagrp = akagrpGot
		for _, actor := range akagrp.Akas {
			if actor.ID != uint(actor_id) {
				actorIDs = append(actorIDs, actor.ID)
			}
		}

	} else {
		for _, grp := range actor.AkaGroups {
			var akagrp models.Aka
			akagrpGot, _ := gorm.G[models.Aka](db).Preload("Akas", nil).Preload("AkaActor", nil).Where("id = ?", grp.ID).First(ctx)
			akagrp = akagrpGot
			groupIDs = append(groupIDs, akagrp.AkaActor.ID)
			for _, actor := range akagrp.Akas {
				if actor.ID != uint(actor_id) {
					actorIDs = append(actorIDs, actor.ID)
				}
			}
		}
	}

	var possibleAkas []models.Actor
	db.Model(&models.Actor{}).
		Table("external_reference_links erl").
		Joins("JOIN external_reference_links erl2 on erl.external_id = erl2 .external_id and erl2.internal_table ='actors'").
		Joins("JOIN actors on actors.id = erl2.internal_db_id").
		Where("erl.internal_table = 'actors' and erl.internal_db_id = ? and erl2.internal_db_id <> erl.internal_db_id ", actor_id).
		Select("distinct actors.*").
		Find(&possibleAkas)

	// check each possible aka isn't already listed in the aka actors list or another aka group
	knownIDs := map[uint]bool{}
	for _, id := range append(append([]uint{}, groupIDs...), actorIDs...) {
		knownIDs[id] = true
	}
	var possibleIDs []uint
	for _, possible := range possibleAkas {
		if strings.HasPrefix(possible.Name, "aka:") || knownIDs[possible.ID] {
			continue
		}
		possibleIDs = append(possibleIDs, possible.ID)
	}

	// batch-load everything with scene averages and scene preloads
	allIDs := append(append(append([]uint{}, groupIDs...), actorIDs...), possibleIDs...)
	loaded, err := models.GetActorsWithSceneAvgByPKs(ctx, allIDs)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
	}
	byID := make(map[uint]models.Actor, len(loaded))
	for _, a := range loaded {
		byID[a.ID] = a
	}

	for _, id := range groupIDs {
		if a, ok := byID[id]; ok {
			akaresp.AkaGroups = append(akaresp.AkaGroups, a)
		}
	}
	for _, id := range actorIDs {
		if a, ok := byID[id]; ok {
			akaresp.Actors = append(akaresp.Actors, a)
		}
	}
	for _, id := range possibleIDs {
		if a, ok := byID[id]; ok {
			akaresp.PossibleAkas = append(akaresp.PossibleAkas, a)
		}
	}
	resp.WriteHeaderAndEntity(http.StatusOK, akaresp)
}
func (i ActorResource) getActorColleagues(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getActorColleagues")
	defer span.End()
	var colleagues []models.Actor
	db, _ := models.GetDB(ctx)

	actor_id, _ := strconv.ParseUint(req.PathParameter("actor-id"), 10, 32)

	db.Model(&models.Actor{}).
		Table("actors a").
		Joins("JOIN scene_cast sc on sc.actor_id = a.id").                                 // find the scenes the actor is in
		Joins("JOIN scene_cast sc2 on sc2.scene_id =sc.scene_id and sc2.actor_id <>a.id"). // find the OTHER actors
		Joins("join actors a2 on a2.id=sc2.actor_id").                                     // get their actor record
		Where("a.id = ? ", actor_id).
		Group("a2.id").
		Order("count(*) desc"). //sequence by most worked with desc
		Select("distinct a2.*").
		Find(&colleagues)

	// batch-load instead of one GetIfExistByPKWithSceneAvg per colleague
	colleagueIDs := make([]uint, 0, len(colleagues))
	for _, actor := range colleagues {
		colleagueIDs = append(colleagueIDs, actor.ID)
	}
	loaded, err := models.GetActorsWithSceneAvgByPKs(ctx, colleagueIDs)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		resp.WriteHeaderAndEntity(http.StatusOK, colleagues)
		return
	}
	byID := make(map[uint]models.Actor, len(loaded))
	for _, a := range loaded {
		byID[a.ID] = a
	}
	for idx, actor := range colleagues {
		if full, ok := byID[actor.ID]; ok {
			colleagues[idx] = full
		}
	}
	resp.WriteHeaderAndEntity(http.StatusOK, colleagues)
}
func (i ActorResource) getActorExtRefs(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.getActorExtRefs")
	defer span.End()
	u64, _ := strconv.ParseUint(req.PathParameter("actor-id"), 10, 32)
	actor_id := uint(u64)
	resp.WriteHeaderAndEntity(http.StatusOK, readExtRefs(ctx, actor_id))
}

func readExtRefs(ctx context.Context, actor_id uint) []models.ExternalReferenceLink {
	ctx, span := XBVRTrace.Start(ctx, "api.readExtRefs")
	defer span.End()
	var extrefs []models.ExternalReferenceLink
	db, _ := models.GetDB(ctx)

	extrefs, _ = gorm.G[models.ExternalReferenceLink](db).Preload("ExternalReference", nil).Where("internal_table = 'actors' and internal_db_id = ?", actor_id).Find(ctx)
	return extrefs
}

func (i ActorResource) editActorExtRefs(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ActorResource.editActorExtRefs")
	defer span.End()
	u64, err := strconv.ParseUint(req.PathParameter("id"), 10, 32)
	id := uint(u64)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var actor models.Actor
	actor.GetIfExistByPK(ctx, id)

	var urls []string
	err = req.ReadEntity(&urls)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var links []models.ExternalReferenceLink

	commonDb, _ := models.GetCommonDB(ctx)

	// find any links that were removed
	links, _ = gorm.G[models.ExternalReferenceLink](commonDb).Preload("ExternalReference", nil).Where("internal_table = 'actors' and internal_db_id = ?", id).Find(ctx)
	for _, link := range links {
		found := false
		for _, url := range urls {
			if url == link.ExternalReference.ExternalURL {
				found = true
				continue
			}
		}
		if !found {
			gorm.G[models.ExternalReferenceLink](commonDb).Where("id = ?", link.ID).Delete(ctx)
			models.AddActionActor(ctx, actor.ID, "edit_actor", "delete", "external_reference_link", link.ExternalReference.ExternalURL)
		}
	}

	// add new links
	for _, url := range urls {
		var extref models.ExternalReference
		extref, _ = gorm.G[models.ExternalReference](commonDb).Preload("XbvrLinks", nil).Where("external_url = ?", url).First(ctx)
		if extref.ID == 0 {
			// create new extref + link
			extref.ExternalSource = extref.DetermineActorScraperByUrl(ctx, url)
			if extref.ExternalSource == "stashdb performer" {
				extref.ExternalId = strings.ReplaceAll(url, "https://stashdb.org/performers/", "")
			} else {
				extref.ExternalId = url
			}
			extref.ExternalURL = url

			extref.XbvrLinks = append(extref.XbvrLinks, models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: id, InternalNameId: actor.Name,
				ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId, MatchType: 0})
			extref.Save(ctx)
			models.AddActionActor(ctx, actor.ID, "edit_actor", "add", "external_reference_link", url)
			if extref.ExternalSource == "stashdb performer" {
				scrape.RefreshPerformer(ctx, extref.ExternalId)
			}
		} else {
			// external reference exists, but check it is linked to this actor
			found := false
			for _, link := range extref.XbvrLinks {
				if link.InternalDbId == id {
					found = true
					continue
				}
			}
			if !found {
				//add a link to the actor
				newLink := models.ExternalReferenceLink{InternalTable: "actors", InternalDbId: id, InternalNameId: actor.Name,
					ExternalReferenceID: extref.ID, ExternalSource: extref.ExternalSource, ExternalId: extref.ExternalId, MatchType: 0}
				newLink.Save(ctx)
				models.AddActionActor(ctx, actor.ID, "edit_actor", "add", "external_reference_link", url)
				if extref.ExternalSource == "stashdb performer" {
					scrape.RefreshPerformer(ctx, extref.ExternalId)
				}
			}
		}
	}
	resp.WriteHeaderAndEntity(http.StatusOK, readExtRefs(ctx, id))
}
