package models

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/avast/retry-go/v4"
	"github.com/markphelps/optional"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

type Actor struct {
	ID        uint      `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`
	UpdatedAt time.Time `json:"-" xbvrbackup:"-"`

	Name   string  `gorm:"uniqueIndex" json:"name" xbvrbackup:"name"`
	Scenes []Scene `gorm:"many2many:scene_cast;" json:"scenes" xbvrbackup:"-"`
	Count  int     `json:"count" xbvrbackup:"-"`

	AvailCount int `json:"avail_count" xbvrbackup:"-"`

	ImageUrl   string  `json:"image_url" xbvrbackup:"image_url"`
	ImageArr   string  `json:"image_arr" gorm:"type:text" xbvrbackup:"image_arr"`
	StarRating float64 `json:"star_rating" xbvrbackup:"star_rating"`
	Favourite  bool    `json:"favourite" gorm:"default:false" xbvrbackup:"favourite"`
	Watchlist  bool    `json:"watchlist" gorm:"default:false" xbvrbackup:"watchlist"`

	BirthDate   time.Time `json:"birth_date" xbvrbackup:"birth_date"`
	Nationality string    `json:"nationality" xbvrbackup:"nationality"`
	Ethnicity   string    `json:"ethnicity" xbvrbackup:"ethnicity"`
	EyeColor    string    `json:"eye_color" xbvrbackup:"eyeColor"`
	HairColor   string    `json:"hair_color" xbvrbackup:"hairColor"`
	Height      int       `json:"height" xbvrbackup:"height"`
	Weight      int       `json:"weight" xbvrbackup:"weight"`
	CupSize     string    `json:"cup_size" xbvrbackup:"cup_size"`
	BandSize    int       `json:"band_size" xbvrbackup:"band_size"`
	WaistSize   int       `json:"waist_size" xbvrbackup:"waist_size"`
	HipSize     int       `json:"hip_size" xbvrbackup:"hip_size"`
	BreastType  string    `json:"breast_type" xbvrbackup:"breast_type"`
	StartYear   int       `json:"start_year" xbvrbackup:"start_year"`
	EndYear     int       `json:"end_year" xbvrbackup:"end_year"`
	Tattoos     string    `json:"tattoos" gorm:"type:text"  xbvrbackup:"tattoos"`
	Piercings   string    `json:"piercings" gorm:"type:text" xbvrbackup:"biercings"`

	Biography string `json:"biography" gorm:"type:text" xbvrbackup:"biography"`
	Aliases   string `json:"aliases" gorm:"size:1000"  xbvrbackup:"aliases"`
	Gender    string `json:"gender" xbvrbackup:"gender"`
	URLs      string `json:"urls" gorm:"type:text" xbvrbackup:"urls"`

	SceneRatingAverage string `json:"scene_rating_average" gorm:"-" `
	AkaGroups          []Aka  `gorm:"many2many:actor_akas;" json:"aka_groups" xbvrbackup:"-"`
}

type RequestActorList struct {
	DlState        optional.String   `json:"dlState"`
	IsAvailable    optional.Bool     `json:"isAvailable"`
	IsAccessible   optional.Bool     `json:"isAccessible"`
	Limit          optional.Int      `json:"limit"`
	Offset         optional.Int      `json:"offset"`
	Lists          []optional.String `json:"lists"`
	Cast           []optional.String `json:"cast"`
	Sites          []optional.String `json:"sites"`
	Tags           []optional.String `json:"tags"`
	Attributes     []optional.String `json:"attributes"`
	JumpTo         optional.String   `json:"jumpTo"`
	MinAge         optional.Int      `json:"min_age"`
	MaxAge         optional.Int      `json:"max_age"`
	MinHeight      optional.Int      `json:"min_height"`
	MaxHeight      optional.Int      `json:"max_height"`
	MinWeight      optional.Int      `json:"min_weight"`
	MaxWeight      optional.Int      `json:"max_weight"`
	MinCount       optional.Int      `json:"min_count"`
	MaxCount       optional.Int      `json:"max_count"`
	MinAvail       optional.Int      `json:"min_avail"`
	MaxAvail       optional.Int      `json:"max_avail"`
	MinRating      optional.Float64  `json:"min_rating"`
	MaxRating      optional.Float64  `json:"max_rating"`
	MinSceneRating optional.Float64  `json:"min_scene_rating"`
	MaxSceneRating optional.Float64  `json:"max_scene_rating"`
	Sort           optional.String   `json:"sort"`
}
type ResponseActorList struct {
	Results            int64   `json:"results"`
	Actors             []Actor `json:"actors"`
	CountAny           int64   `json:"count_any"`
	CountAvailable     int64   `json:"count_available"`
	CountDownloaded    int64   `json:"count_downloaded"`
	CountNotDownloaded int64   `json:"count_not_downloaded"`
	CountHidden        int64   `json:"count_hidden"`
	Offset             int     `json:"offset"`
}

type ActorLink struct {
	Url  string `json:"url"`
	Type string `json:"type"`
}

func (i *Actor) Save(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.Save")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	commonDb, _ := GetCommonDB(ctx)

	var err error = retry.Do(
		func() error {
			return saveGeneric(ctx, commonDb, i, i.ID)
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
	}

	return nil
}

func (i *Actor) CountActorTags(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.CountActorTags")
	defer span.End()
	commonDb, _ := GetCommonDB(ctx)
	countActorTags(ctx, commonDb)
}

func countActorTags(ctx context.Context, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "models.countActorTags")
	defer span.End()
	type CountResults struct {
		ID            int
		Cnt           int
		Existingcnt   int
		IsAvailable   int
		Existingavail int
	}

	var results []CountResults

	// avail_count excludes hidden scenes, consistent with the availability
	// filters and the actor scene-rating subqueries
	db.Model(&Actor{}).
		Select("actors.id, count as existingcnt, count(*) cnt, sum(case when scenes.is_hidden = 0 then scenes.is_available else 0 end) is_available, avail_count as existingavail").
		Group("actors.id").
		Joins("join scene_cast on scene_cast.actor_id = actors.id").
		Joins("join scenes on scenes.id=scene_cast.scene_id and scenes.deleted_at is null").
		Scan(&results)

	for i := range results {
		if results[i].Cnt != results[i].Existingcnt || results[i].IsAvailable != results[i].Existingavail {
			// update directly instead of First+Save per actor
			db.Model(&Actor{}).Where("id = ?", results[i].ID).
				Updates(map[string]interface{}{"count": results[i].Cnt, "avail_count": results[i].IsAvailable})
		}
	}
}
func QueryActorFull(ctx context.Context, r RequestActorList) ResponseActorList {
	ctx, span := XBVRTrace.Start(ctx, "models.QueryActorFull")
	defer span.End()
	var actors []Actor
	r.Limit = optional.NewInt(100)
	r.Offset = optional.NewInt(0)

	q := QueryActors(ctx, r, true)
	actors = q.Actors

	for len(actors) < int(q.Results) {
		r.Offset = optional.NewInt(len(actors))
		q := QueryActors(ctx, r, true)
		if len(q.Actors) == 0 {
			// no more rows (count changed between queries); avoid infinite loop
			break
		}
		actors = append(actors, q.Actors...)
	}

	q.Actors = actors
	return q
}

// actorAccessibleSceneExists matches actors that have at least one scene
// playable right now: non-hidden, has a video file, and its volume is online.
// Used by the "Available right now" availability preset. It intentionally does
// NOT rely on actors.avail_count — that column is only refreshed on
// scrape/import/clean-tags, while is_available/is_accessible are maintained
// immediately by Scene.UpdateStatus().
//
// The predicate is an UNCORRELATED in-subquery on purpose: the database
// materializes it once per statement, whereas a correlated subquery runs per
// actor row — a full scene_cast scan per row when scene_cast_actor_id_IDX is
// missing, and pathologically slow on MySQL either way (measured: ~54s vs
// ~14ms on 30k actors/120k scene_cast rows in sqlite without the index).
const actorAccessibleSceneExists = "actors.id in (select sc.actor_id from scene_cast sc join scenes s on s.id=sc.scene_id and s.deleted_at is null and s.is_hidden = 0 and s.is_available = 1 and s.is_accessible = 1)"

func QueryActors(ctx context.Context, r RequestActorList, enablePreload bool) ResponseActorList {
	ctx, span := XBVRTrace.Start(ctx, "models.QueryActors")
	defer span.End()
	limit := r.Limit.OrElse(100)
	offset := r.Offset.OrElse(0)

	commonDb, _ := GetCommonDB(ctx)

	var out ResponseActorList

	preCountTx, tx := queryActors(ctx, commonDb, r)

	countActorAvailability(ctx, preCountTx, &out)

	tx.Count(&out.Results)

	if r.JumpTo.OrElse("") != "" {
		// if we want to jump to actors starting with a specific letter, then we need to work out the offset to them
		cnt := 0
		// gorm v2 chains mutate in place when the receiver isn't flagged for
		// cloning; fork so the distinct-name select doesn't leak into the
		// subsequent ID pluck on tx.
		txList := tx.Session(&gorm.Session{}).Select(`distinct actors.name`)
		txList.Find(&out.Actors)
		for idx, actor := range out.Actors {
			if strings.ToLower(actor.Name) >= strings.ToLower(r.JumpTo.OrElse("")) {
				break
			}
			cnt = idx
		}
		offset = (cnt / limit) * limit
	}
	out.Offset = offset

	// Two-phase pagination. Phase 1 plucks only the page's actor IDs: the
	// scene_rating_average AVG subquery must not be in this query's SELECT —
	// with ORDER BY the database evaluates SELECT expressions for every
	// *matching* row before LIMIT applies, so the page cost would scale with
	// the number of matched actors instead of the rows displayed.
	var ids []uint
	if err := tx.Limit(limit).Offset(offset).Pluck("actors.id", &ids).Error; err != nil {
		slog.ErrorContext(ctx, "Failed to pluck actor ids", "error", err)
	}

	// Phase 2: full rows, the Scenes preload, and scene_rating_average for
	// just this page (the AVG subquery runs once per displayed row).
	actors, err := GetActorsWithSceneAvgByPKs(ctx, ids)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load actors with scene average", "error", err)
	}
	out.Actors = orderActorsByIDs(ctx, actors, ids)

	return out
}

// orderActorsByIDs restores the phase-1 page order — the IN(...) fetch in
// phase 2 does not preserve it.
func orderActorsByIDs(ctx context.Context, actors []Actor, ids []uint) []Actor {
	ctx, span := XBVRTrace.Start(ctx, "models.orderActorsByIDs")
	defer span.End()
	byID := make(map[uint]Actor, len(actors))
	for _, a := range actors {
		byID[a.ID] = a
	}
	out := make([]Actor, 0, len(ids))
	for _, id := range ids {
		if a, ok := byID[id]; ok {
			out = append(out, a)
		}
	}
	return out
}

// countActorAvailability computes the per-availability-option badge counts
// under the other active filters (mirrors QueryScenes); CountHidden stays 0 —
// actors have no hidden flag. Each count applies its preset's clause, see
// queryActors.
func countActorAvailability(ctx context.Context, preCountTx *gorm.DB, out *ResponseActorList) {
	ctx, span := XBVRTrace.Start(ctx, "models.countActorAvailability")
	defer span.End()
	// gorm v2 chains mutate in place when the receiver isn't flagged for
	// cloning, so base each option count on a fresh Session copy of the
	// pre-count query to avoid clauses accumulating across the badge counts.
	preCountTx.Session(&gorm.Session{}).Count(&out.CountAny)
	preCountTx.Session(&gorm.Session{}).Where(actorAccessibleSceneExists).Count(&out.CountAvailable)
	preCountTx.Session(&gorm.Session{}).Where("actors.avail_count > 0").Count(&out.CountDownloaded)
	preCountTx.Session(&gorm.Session{}).Where("actors.avail_count = 0").Count(&out.CountNotDownloaded)
}

// queryActors builds the actor list query (all filters and the sort) so tests
// can drive it with an in-memory DB, mirroring queryScenes. preCountTx is
// captured before the availability filter so per-option counts can be computed
// under the remaining filters.
//
// Availability is driven solely by the isAvailable/isAccessible flags;
// r.DlState is deliberately ignored for actors (the old UI always sends
// dlState:"available" but has no control for it).
func queryActors(ctx context.Context, db *gorm.DB, r RequestActorList) (*gorm.DB, *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "models.queryActors")
	defer span.End()
	tx := db.Model(&Actor{})

	for _, i := range r.Lists {
		if i.OrElse("") == "watchlist" {
			tx = tx.Where("actors.watchlist = ?", true)
		}
		if i.OrElse("") == "favourite" {
			tx = tx.Where("actors.favourite = ?", true)
		}
	}

	// handle Attribute selections
	var orAttribute []string
	var andAttribute []string
	combinedWhere := ""
	for idx, attribute := range r.Attributes {
		truefalse := true
		fieldName := attribute.OrElse("")
		erlAlias := "external_reference_links_f" + strconv.Itoa(idx)

		if strings.HasPrefix(fieldName, "!") { // ! prefix indicate NOT filtering
			truefalse = false
			fieldName = fieldName[1:]
		}

		fieldName = strings.TrimPrefix(fieldName, "&") // & prefix indicate must have filtering

		value := ""
		where := ""

		countries := GetCountryList(ctx)
		attributes := [][2]string{{"Cup Size ", "cup_size"}, {"Hair Color ", "hair_color"}, {"Eye Color ", "eye_color"}, {"Nationality ", "nationality"}, {"Gender ", "gender"}, {"Ethnicity ", "ethnicity"}, {"Breast Type ", "breast_type"}}
		for _, attribute := range attributes {
			if strings.HasPrefix(fieldName, attribute[0]) {
				value = fieldName[len(attribute[0]):]
				if attribute[0] == "Nationality " {
					for _, c := range countries {
						if c.Name == value {
							value = c.Code
						}
					}
				}
				if truefalse {
					where = attribute[1] + " = '" + value + "'"
				} else {
					where = attribute[1] + " <> '" + value + "'"
				}
			}
		}

		switch fieldName {
		case "In Watchlist":
			if truefalse {
				where = "actors.watchlist = 1"
			} else {
				where = "actors.watchlist = 0"
			}
		case "Is Scripted":
			if truefalse {
				where = "is_scripted = 1"
			} else {
				where = "is_scripted = 0"
			}
		case "Is Favourite":
			if truefalse {
				where = "actors.favourite = 1"
			} else {
				where = "actors.favourite = 0"
			}
		case "Has Rating":
			if truefalse {
				where = "actors.star_rating > 0"
			} else {
				where = "actors.star_rating = 0"
			}
		case "Aka Group":
			if truefalse {
				where = "name like 'aka:%'"
			} else {
				where = "name not like 'aka:%'"
			}
		case "In An Aka Group":
			if truefalse {
				where = "(select count(*) from actor_akas " + " where actor_akas.actor_id = actors.id) > 0"
			} else {
				where = "(select count(*) from actor_akas " + " where actor_akas.actor_id = actors.id) = 0"
			}
		case "Has Image":
			if truefalse {
				where = "image_url is not null and image_url <> ''"
			} else {
				where = "image_url is null or image_url = ''"
			}
		case "Possible Aka":
			// find where the stashdb actor is linked to more than 1 xbv actor
			if truefalse {
				where = "(select count(*) from external_reference_links " + erlAlias + " join external_reference_links " + erlAlias + "_2" + " on " + erlAlias + ".external_id = " + erlAlias + "_2" + ".external_id and " + erlAlias + "_2" + " .internal_db_id <> " + erlAlias + ".internal_db_id  where " + erlAlias + ".internal_db_id = actors.id and " + erlAlias + ".`external_source` = 'stashdb performer') > 0"
			} else {
				where = "(select count(*) from external_reference_links " + erlAlias + " join external_reference_links " + erlAlias + "_2" + " on " + erlAlias + ".external_id = " + erlAlias + "_2" + ".external_id and " + erlAlias + "_2" + " .internal_db_id <> " + erlAlias + ".internal_db_id  where " + erlAlias + ".internal_db_id = actors.id and " + erlAlias + ".`external_source` = 'stashdb performer') = 0"
			}
		case "Has Stashdb Link":
			if truefalse {
				where = "(select count(*) from external_reference_links " + erlAlias + " where " + erlAlias + ".internal_db_id = actors.id and " + erlAlias + ".`external_source` = 'stashdb performer') > 0"
			} else {
				where = "(select count(*) from external_reference_links " + erlAlias + " where " + erlAlias + ".internal_db_id = actors.id and " + erlAlias + ".`external_source` = 'stashdb performer') = 0"
			}
		case "Multiple Stashdb Links":
			// find where actor is link to more than 1 stashdb actor, indicates dups in stashdb
			if truefalse {
				where = "(select count(*) from external_reference_links " + erlAlias + " where " + erlAlias + ".internal_db_id = actors.id and " + erlAlias + ".`external_source` = 'stashdb performer') > 1"
			} else {
				// negation of "> 1" is "<= 1" — actors with exactly one link are not duplicates
				where = "(select count(*) from external_reference_links " + erlAlias + " where " + erlAlias + ".internal_db_id = actors.id and " + erlAlias + ".`external_source` = 'stashdb performer') <= 1"
			}
		case "Rating 0", "Rating .5", "Rating 1", "Rating 1.5", "Rating 2", "Rating 2.5", "Rating 3", "Rating 3.5", "Rating 4", "Rating 4.5", "Rating 5":
			if truefalse {
				where = "actors.star_rating = " + fieldName[7:]
			} else {
				where = "actors.star_rating <> " + fieldName[7:]
			}
		case "Has Tattoo":
			if truefalse {
				where = "tattoos not in ('','[]')"
			} else {
				where = "tattoos in ('','[]')"
			}
		case "Has Piercing":
			if truefalse {
				where = "piercings not in ('','[]')"
			} else {
				where = "piercings in ('','[]')"
			}
		case "No Cup Size":
			if truefalse {
				where = "cup_size is null or cup_size = ''"
			} else {
				where = "cup_size is not null and cup_size <> ''"
			}
		}
		switch firstchar := string(attribute.OrElse(" ")[0]); firstchar {
		case "&", "!":
			andAttribute = append(andAttribute, where)
		default:
			orAttribute = append(orAttribute, where)
		}
	}
	if len(orAttribute) > 0 {
		combinedWhere = "(" + strings.Join(orAttribute, " or ") + ")"
	}
	if len(andAttribute) > 0 {
		if combinedWhere == "" {
			combinedWhere = strings.Join(andAttribute, " and ")
		} else {
			combinedWhere = combinedWhere + " and " + strings.Join(andAttribute, " and ")
		}
	}
	tx = tx.Where(combinedWhere)

	var cast []string
	var excludedCast []string
	for _, i := range r.Cast {
		switch firstchar := string(i.OrElse(" ")[0]); firstchar {
		case "!":
			exCast, _ := i.Get()
			excludedCast = append(excludedCast, exCast[1:])
		default:
			cast = append(cast, i.OrElse(""))
		}
	}
	if len(cast) > 0 {
		tx = tx.Where("actors.name IN (?)", cast)
	}
	if len(excludedCast) > 0 {
		tx = tx.Where("actors.name NOT IN (?)", excludedCast)
	}

	if r.MinAge.OrElse(0) > 18 || r.MaxAge.OrElse(100) < 100 {
		startRange := time.Now().AddDate(r.MinAge.OrElse(0)*-1, 0, 0)
		endRange := time.Now().AddDate(r.MaxAge.OrElse(0)*-1, 0, 0)
		tx = tx.Where("actors.birth_date <= ? and actors.birth_date >= ?", startRange, endRange)
	}
	if r.MinHeight.OrElse(120) > 120 {
		tx = tx.Where("actors.height >= ?", r.MinHeight.OrElse(120))
	}
	if r.MaxHeight.OrElse(220) < 220 {
		tx = tx.Where("actors.height <= ?", r.MaxHeight.OrElse(220))
	}
	if r.MinWeight.OrElse(25) > 25 {
		tx = tx.Where("actors.weight >= ?", r.MinWeight.OrElse(25))
	}
	if r.MaxWeight.OrElse(150) < 150 {
		tx = tx.Where("actors.weight <= ?", r.MaxWeight.OrElse(150))
	}
	if r.MinCount.OrElse(0) > 0 {
		tx = tx.Where("actors.`count` >= ?", r.MinCount.OrElse(0))
	}
	if r.MaxCount.OrElse(150) < 150 {
		tx = tx.Where("actors.`count` <= ?", r.MaxCount.OrElse(150))
	}
	if r.MinAvail.OrElse(0) > 0 {
		tx = tx.Where("actors.avail_count >= ?", r.MinAvail.OrElse(0))
	}
	if r.MaxAvail.OrElse(150) < 150 {
		tx = tx.Where("actors.avail_count <= ?", r.MinAvail.OrElse(150))
	}
	if r.MinRating.OrElse(0) > 0 {
		tx = tx.Where("actors.star_rating >= ?", r.MinRating.OrElse(0))
	}
	if r.MaxRating.OrElse(5) < 5 {
		tx = tx.Where("actors.star_rating <= ?", r.MaxRating.OrElse(5))
	}
	if r.MinSceneRating.OrElse(0) > 0 {
		tx = tx.Where("(select AVG(s.star_rating) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id and s.star_rating > 0 and is_hidden=0) >= ?", r.MinSceneRating.OrElse(0))
	}
	if r.MaxSceneRating.OrElse(5) < 5 {
		tx = tx.Where("(select AVG(s.star_rating) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id and s.star_rating > 0 and is_hidden=0) <= ?", r.MaxSceneRating.OrElse(50))
	}
	var sites []string
	var mustHaveSites []string
	var excludedSites []string
	for _, i := range r.Sites {
		switch firstchar := string(i.OrElse(" ")[0]); firstchar {
		case "&":
			inclSite, _ := i.Get()
			mustHaveSites = append(mustHaveSites, inclSite[1:])
		case "!":
			exSite, _ := i.Get()
			excludedSites = append(excludedSites, exSite[1:])
		default:
			sites = append(sites, i.OrElse(""))
		}
	}
	if len(sites) > 0 {
		tx = tx.Where("(select count(*) from scene_cast sc join scenes s on s.id=sc.scene_id join sites on sites.id = s.scraper_id where sc.actor_id=actors.id and sites.name IN (?)) > 0", sites)
	}
	for idx, musthave := range mustHaveSites {
		scAlias := "sc_i" + strconv.Itoa(idx)
		sceneAlias := "s_i" + strconv.Itoa(idx)
		siteAlias := "st_i" + strconv.Itoa(idx)
		tx = tx.
			Joins("join scene_cast "+scAlias+" on "+scAlias+".actor_id=actors.id").
			Joins("join scenes "+sceneAlias+" on "+sceneAlias+".id="+scAlias+".scene_id").
			Joins("join sites "+siteAlias+" on "+siteAlias+".id="+sceneAlias+".scraper_id and "+siteAlias+".name = ?", musthave)
	}
	if len(excludedSites) > 0 {
		tx = tx.Where("(select count(*) from scene_cast sc join scenes s on s.id=sc.scene_id join sites on sites.id = s.scraper_id where sc.actor_id=actors.id and sites.name IN (?)) = 0", excludedSites)
	}

	switch r.Sort.OrElse("") {
	case "name_asc":
		tx = tx.Order("name asc")
	case "name_desc":
		tx = tx.Order("name desc")
	case "rating_desc":
		tx = tx.
			Where("actors.star_rating > ?", 0).
			Order("actors.star_rating desc")
	case "rating_asc":
		tx = tx.
			Where("actors.star_rating > ?", 0).
			Order("actors.star_rating asc")
	case "scene_rating_desc":
		tx = tx.
			Order("(select AVG(s.star_rating) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id and s.star_rating > 0  and is_hidden=0) desc, (select count(*) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id and s.star_rating > 0 and is_hidden=0) desc, (select count(*) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id) desc")
	case "scene_release_desc":
		tx = tx.
			Order("IFNULL((select max(s.release_date) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id),'1970-01-01') DESC, actors.avail_count desc, actors.`count` desc")
	case "scene_added_desc":
		tx = tx.
			Order("IFNULL((select max(s.created_at) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id),'1970-01-01') DESC, actors.avail_count desc, actors.`count` desc")
	case "file_added_desc":
		tx = tx.
			Order("IFNULL((select max(s.added_date) from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id),'1970-01-01') DESC, actors.avail_count desc, actors.`count` desc")
	case "birthday_desc":
		tx = tx.Order("birth_date desc")
	case "birthday_asc":
		tx = tx.Order("birth_date asc")
	case "added_desc":
		tx = tx.Order("created_at desc")
	case "added_asc":
		tx = tx.Order("created_at asc")
	case "modified_desc":
		tx = tx.Order("updated_at desc")
	case "modified_asc":
		tx = tx.Order("updated_at asc")
	case "random":
		if dbConn.Driver == "mysql" {
			tx = tx.Order("rand()")
		} else {
			tx = tx.Order("random()")
		}
	case "scene_count_desc":
		tx = tx.
			Order("actors.`count` desc, actors.name")
	case "scene_available_desc":
		tx = tx.
			Order("actors.`avail_count` desc, actors.name")
	default:
		tx = tx.Order("name asc")
	}

	preCountTx := tx.Session(&gorm.Session{})
	tx = tx.Session(&gorm.Session{})
	preCountTx = preCountTx.Group("actors.id")
	tx = tx.Group("actors.id")

	// Apply availability after counting (mirrors queryScenes).
	// isAccessible=false is never produced by the client presets and is ignored.
	switch {
	case r.IsAvailable.Present() && !r.IsAvailable.OrElse(true):
		// Not downloaded: no non-hidden available scenes (avail_count excludes hidden).
		tx = tx.Where("actors.avail_count = 0")
	case r.IsAccessible.Present() && r.IsAccessible.OrElse(false):
		// Available right now: live check — avail_count can be stale, so the
		// default view must not depend on it.
		tx = tx.Where(actorAccessibleSceneExists)
	case r.IsAvailable.Present() && r.IsAvailable.OrElse(false):
		// Downloaded: cheap denormalized column (same semantics as the card badge).
		tx = tx.Where("actors.avail_count > 0")
	}

	return preCountTx, tx
}

func (o *Actor) GetIfExist(ctx context.Context, id string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.GetIfExist")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	commonDb, _ := GetCommonDB(ctx)

	got, err := gorm.G[Actor](commonDb).Preload("Scenes", func(db gorm.PreloadBuilder) error {
		db.Where("is_hidden = 0")
		return nil
	}).Where("name = ?", id).First(ctx)
	if err == nil {
		*o = got
	}
	return err
}

func (o *Actor) GetIfExistByPK(ctx context.Context, id uint) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.GetIfExistByPK")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	commonDb, _ := GetCommonDB(ctx)

	got, err := gorm.G[Actor](commonDb).Preload("Scenes", func(db gorm.PreloadBuilder) error {
		db.Where("is_hidden = 0")
		return nil
	}).Where("id = ?", id).First(ctx)
	if err == nil {
		*o = got
	}
	return err
}

func (o *Actor) GetIfExistByPKWithSceneAvg(ctx context.Context, id uint) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.GetIfExistByPKWithSceneAvg")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	commonDb, _ := GetCommonDB(ctx)

	got, err := gorm.G[Actor](commonDb).
		Select(`actors.*, 
	(select AVG(s.star_rating) scene_avg from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id and s.star_rating > 0 and is_hidden=0) as scene_rating_average`).
		Preload("Scenes", func(db gorm.PreloadBuilder) error {
			db.Order("release_date DESC").Where("is_hidden = 0")
			return nil
		}).
		Where("id = ?", id).First(ctx)
	if err == nil {
		*o = got
	}
	return err
}

// GetActorsWithSceneAvgByPKs batch-loads actors with their scene rating
// average and visible scenes, replacing per-actor GetIfExistByPKWithSceneAvg
// calls in loops (N+1 with full scene preloads per actor).
func GetActorsWithSceneAvgByPKs(ctx context.Context, ids []uint) (ret1 []Actor, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.GetActorsWithSceneAvgByPKs")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	var actors []Actor
	if len(ids) == 0 {
		return actors, nil
	}
	commonDb, _ := GetCommonDB(ctx)

	actors, err := gorm.G[Actor](commonDb).
		Select(`actors.*,
	(select AVG(s.star_rating) scene_avg from scene_cast sc join scenes s on s.id=sc.scene_id where sc.actor_id =actors.id and s.star_rating > 0 and is_hidden=0) as scene_rating_average`).
		Preload("Scenes", func(db gorm.PreloadBuilder) error {
			db.Order("release_date DESC").Where("is_hidden = 0")
			return nil
		}).
		Where("actors.id in (?)", ids).Find(ctx)
	return actors, err
}

func (i *Actor) AddToImageArray(ctx context.Context, newValue string) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.AddToImageArray")
	defer span.End()
	var array []string
	if newValue == "" {
		return false
	}
	newValue = strings.TrimSuffix(newValue, "/")
	if i.ImageArr == "" {
		i.ImageArr = "[]"
	}

	json.Unmarshal([]byte(i.ImageArr), &array)
	for idx, item := range array {
		if strings.EqualFold(item, newValue) {
			// if we are adding an image that is the main actor image, put it at the begining
			if strings.EqualFold(newValue, i.ImageUrl) && idx > 0 {
				array = append(array[:idx], array[idx+1:]...)
				array = append([]string{item}, array...)
				jsonString, _ := json.Marshal(array)
				i.ImageArr = string(jsonString)
			}
			return false
		}
	}
	if newValue == i.ImageUrl {
		array = append([]string{newValue}, array...)
	} else {
		array = append(array, newValue)
	}
	jsonString, _ := json.Marshal(array)
	i.ImageArr = string(jsonString)
	return true
}
func (i *Actor) AddToActorUrlArray(ctx context.Context, newValue ActorLink) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.AddToActorUrlArray")
	defer span.End()
	if newValue.Url == "" {
		return false
	}
	newValue.Url = strings.TrimSuffix(newValue.Url, "/")
	var array []ActorLink
	if i.URLs == "" {
		i.URLs = "[]"
	}
	json.Unmarshal([]byte(i.URLs), &array)
	for _, item := range array {
		if strings.EqualFold(item.Url, newValue.Url) {
			return false
		}
	}
	array = append(array, newValue)
	jsonString, _ := json.Marshal(array)
	i.URLs = string(jsonString)
	return true
}
func (i *Actor) AddToTattoos(ctx context.Context, newValue string) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.AddToTattoos")
	defer span.End()
	updated := false
	if newValue != "" {
		i.Tattoos, updated = addToStringArray(ctx, i.Tattoos, newValue)
	}
	return updated
}
func (i *Actor) AddToPiercings(ctx context.Context, newValue string) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.AddToPiercings")
	defer span.End()
	updated := false
	if newValue != "" {
		i.Piercings, updated = addToStringArray(ctx, i.Piercings, newValue)
	}
	return updated
}
func (i *Actor) AddToAliases(ctx context.Context, newValue string) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.Actor.AddToAliases")
	defer span.End()
	updated := false
	if newValue != "" {
		i.Aliases, updated = addToStringArray(ctx, i.Aliases, newValue)
	}
	return updated
}
func addToStringArray(ctx context.Context, inputArray string, newValue string) (string, bool) {
	ctx, span := XBVRTrace.Start(ctx, "models.addToStringArray")
	defer span.End()
	var array []string
	if inputArray == "" {
		inputArray = "[]"
	}
	json.Unmarshal([]byte(inputArray), &array)
	for _, item := range array {
		if strings.EqualFold(item, newValue) {
			return inputArray, false
		}
	}
	array = append(array, newValue)
	jsonString, _ := json.Marshal(array)
	return string(jsonString), true
}

func (a *Actor) CheckForSetImage(ctx context.Context) bool {
	ctx,
		// check if the field was deleted by the user,
		span := XBVRTrace.Start(ctx, "models.Actor.CheckForSetImage")
	defer span.End()

	commonDb, _ := GetCommonDB(ctx)
	action, err := gorm.G[ActionActor](commonDb).Where("source = 'edit_actor' and actor_id = ? and changed_column = 'image_url' and action_type = 'setimage'", a.ID).Order("ID desc").First(ctx)
	return err == nil && action.ID != 0
}

func (a *Actor) CheckForUserDeletes(ctx context.Context, fieldName string, newValue string) bool {
	ctx,
		// check if the field was deleted by the user,
		span := XBVRTrace.Start(ctx, "models.Actor.CheckForUserDeletes")
	defer span.End()

	commonDb, _ := GetCommonDB(ctx)
	action, err := gorm.G[ActionActor](commonDb).Where("source = 'edit_actor' and actor_id = ? and changed_column = ? and new_value = ?", a.ID, fieldName, newValue).Order("ID desc").First(ctx)
	if err == nil && action.ID != 0 && action.ActionType == "delete" {
		return true
	}
	return false
}
