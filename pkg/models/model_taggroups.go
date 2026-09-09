package models

import (
	"context"
	"log/slog"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"

	"github.com/avast/retry-go/v4"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

type TagGroup struct {
	ID            uint      `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	CreatedAt     time.Time `json:"-" xbvrbackup:"-"`
	UpdatedAt     time.Time `json:"-" xbvrbackup:"-"`
	Name          string    `json:"name" xbvrbackup:"name"`
	TagGroupTagId uint      `json:"tag_group_tag_id" xbvrbackup:"-"`

	TagGroupTag Tag   `gorm:"foreignKey:TagGroupTagId; references:ID" json:"tag_group_tag"  xbvrbackup:"tag_group_tag"`
	Tags        []Tag `gorm:"many2many:tag_group_tags;" json:"tags"  xbvrbackup:"tags"`
}

func (i *TagGroup) Save(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.TagGroup.Save")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	err := retry.Do(
		func() error {
			return saveGeneric(ctx, db, i, i.ID)
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
	}

	return nil
}

func (o *TagGroup) GetIfExistByPK(ctx context.Context, id uint) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.TagGroup.GetIfExistByPK")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	got, err := gorm.G[TagGroup](db).Preload("Tags", nil).Where("id = ?", id).First(ctx)
	if err == nil {
		*o = got
	}
	return err
}

func (o *TagGroup) GetIfExistByName(ctx context.Context, name string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.TagGroup.GetIfExistByName")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	got, err := gorm.G[TagGroup](db).Preload("Tags", nil).Where("name = ?", name).First(ctx)
	if err == nil {
		*o = got
	}
	return err
}

func (o *TagGroup) UpdateSceneTagRecords(ctx context.Context) {
	ctx, span := XBVRTrace.Start(

		// Queries to update the scene_tags table for the tag group are complex but fast.
		//  Significating faster than iterating through the results of multiple simpler queries.
		// 	The Raw Sql used is compatible between mysql & sqlite
		ctx, "models.TagGroup.UpdateSceneTagRecords")
	defer span.End()
	db, _ := GetDB(ctx)

	// add missing scene_cast records for tag groups
	db.Exec(`
	insert into scene_tags
	select distinct st.scene_id, tg.tag_group_tag_id 
	from tag_groups tg
	join tag_group_tags tgt on tgt.tag_group_id =tg.id
	join scene_tags st on st.tag_id = tgt.tag_id 
	left join scene_tags st2 on st2.scene_id = st.scene_id  and st2.tag_id  = tg.tag_group_tag_id
	where st2.tag_id is NULL 
	`)

	// delete scene_tags for tag groups that have been removed
	db.Exec(`
	with SceneIds as (
		select distinct tg.id, st.scene_id
			from tag_groups tg  
			join tag_group_tags tgt on tgt.tag_group_id =tg.id 
			join scene_tags st on st.tag_id=tgt.tag_id 
			),
		DeleteRows as (
			select distinct tg.tag_group_tag_id, st.scene_id  from tag_groups tg
			join scene_tags st on st.tag_id=tg.tag_group_tag_id  
			left join SceneIds si on si.id=tg.id and st.scene_id= si.scene_id
			where si.scene_id is null
		)
		delete from scene_tags
		where EXISTS (
		Select 1 from DeleteRows
		WHERE DeleteRows.scene_id=scene_tags.scene_id  
		  AND DeleteRows.tag_group_tag_id=scene_tags.tag_id
		)
	`)

	var tag Tag
	tag.CountTags(ctx)
}
