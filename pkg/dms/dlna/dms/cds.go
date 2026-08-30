package dms

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/ffprobe"
	"github.com/markphelps/optional"
	"github.com/xbapps/xbvr/pkg/dms/dlna"
	"github.com/xbapps/xbvr/pkg/dms/upnp"
	"github.com/xbapps/xbvr/pkg/dms/upnpav"
	"github.com/xbapps/xbvr/pkg/models"
)

type browse struct {
	ObjectID       string
	BrowseFlag     string
	Filter         string
	StartingIndex  int
	RequestedCount int
}

type contentDirectoryService struct {
	*Server
	upnp.Eventing
}

func FormatDurationSexagesimal(ctx context.Context, d time.Duration) string {
	ns := d % time.Second
	d /= time.Second
	s := d % 60
	d /= 60
	m := d % 60
	d /= 60
	h := d
	ret := fmt.Sprintf("%d:%02d:%02d.%09d", h, m, s, ns)
	ret = strings.TrimRight(ret, "0")
	ret = strings.TrimRight(ret, ".")
	return ret
}

func (cds *contentDirectoryService) updateIDString() string {
	return fmt.Sprintf("%d", uint32(os.Getpid()))
}

// Turns the given entry and DMS host into a UPnP object. A nil object is
// returned if the entry is not of interest.
func (me *contentDirectoryService) cdsObjectToUpnpavObject(ctx context.Context, cdsObject object, fileInfo os.FileInfo, host, userAgent string) (ret interface{}, err error) {
	entryFilePath := cdsObject.FilePath()
	ignored, err := me.IgnorePath(ctx, entryFilePath)
	if err != nil {
		return
	}
	if ignored {
		return
	}
	obj := upnpav.Object{
		ID:         cdsObject.ID(ctx),
		Restricted: 1,
		ParentID:   cdsObject.ParentID(ctx),
	}
	if fileInfo.IsDir() {
		obj.Class = "object.container.storageFolder"
		obj.Title = fileInfo.Name()
		ret = upnpav.Container{Object: obj}
		return
	}
	if !fileInfo.Mode().IsRegular() {
		// slog.DebugContext(ctx, "path ignored: non-regular file", "path", cdsObject.FilePath())
		return
	}
	mimeType, err := MimeTypeByPath(ctx, entryFilePath)
	if err != nil {
		return
	}
	// Use IsMedia() below if images should be shown
	if !mimeType.IsVideo() {
		// slog.DebugContext(ctx, "path ignored: non-media file", "path", cdsObject.FilePath(), "mimeType", mimeType)
		return
	}
	iconURI := (&url.URL{
		Scheme: "http",
		Host:   host,
		Path:   iconPath,
		RawQuery: url.Values{
			"path": {cdsObject.Path},
		}.Encode(),
	}).String()
	obj.Icon = iconURI
	// TODO(anacrolix): This might not be necessary due to item res image
	// element.
	obj.AlbumArtURI = iconURI
	obj.Class = "object.item." + mimeType.Type() + "Item"
	var (
		ffInfo        *ffprobe.Info
		nativeBitrate uint
		resDuration   string
	)
	if obj.Title == "" {
		obj.Title = fileInfo.Name()
	}
	resolution := func() string {
		if ffInfo != nil {
			for _, strm := range ffInfo.Streams {
				if strm["codec_type"] != "video" {
					continue
				}
				width := strm["width"]
				height := strm["height"]
				return fmt.Sprintf("%.0fx%.0f", width, height)
			}
		}
		return ""
	}()
	item := upnpav.Item{
		Object: obj,
		// Capacity: 1 for raw, 1 for icon, plus transcodes.
		Res: make([]upnpav.Resource, 0, 2+len(transcodes)),
	}
	item.Res = append(item.Res, upnpav.Resource{
		URL: (&url.URL{
			Scheme: "http",
			Host:   host,
			Path:   resPath,
			RawQuery: url.Values{
				"path": {cdsObject.Path},
			}.Encode(),
		}).String(),
		ProtocolInfo: fmt.Sprintf("http-get:*:%s:%s", mimeType, dlna.ContentFeatures{
			SupportRange: true,
		}.String(ctx)),
		Bitrate:    nativeBitrate,
		Duration:   resDuration,
		Size:       uint64(fileInfo.Size()),
		Resolution: resolution,
	})
	if mimeType.IsVideo() {
		if !me.NoTranscode {
			item.Res = append(item.Res, transcodeResources(ctx, host, cdsObject.Path, resolution, resDuration)...)
		}
	}
	if mimeType.IsVideo() || mimeType.IsImage() {
		item.Res = append(item.Res, upnpav.Resource{
			URL: (&url.URL{
				Scheme: "http",
				Host:   host,
				Path:   iconPath,
				RawQuery: url.Values{
					"path": {cdsObject.Path},
					"c":    {"jpeg"},
				}.Encode(),
			}).String(),
			ProtocolInfo: "http-get:*:image/jpeg:DLNA.ORG_PN=JPEG_TN",
		})
	}
	ret = item
	return
}

func (me *contentDirectoryService) xbaseFileToContainer(ctx context.Context, file models.File, parent string, host string) interface{} {
	obj := upnpav.Object{
		ID:         fmt.Sprintf("file-%v", file.ID),
		Restricted: 1,
		ParentID:   parent,
		Title:      file.Filename,
	}

	mimeType := "video/mp4"

	item := upnpav.Item{
		Object: obj,
		Res:    make([]upnpav.Resource, 0, 2),
	}

	item.Res = append(item.Res, upnpav.Resource{
		URL: (&url.URL{
			Scheme: "http",
			Host:   host,
			Path:   resPath,
			RawQuery: url.Values{
				"file": {fmt.Sprintf("%v", file.ID)},
			}.Encode(),
		}).String(),
		ProtocolInfo: fmt.Sprintf("http-get:*:%s:%s", mimeType, dlna.ContentFeatures{
			SupportRange: true,
		}.String(ctx)),
		Bitrate: uint(file.VideoBitRate),
		// Duration:   resDuration,
		Size: uint64(file.Size),
		// Resolution: resolution,
	})

	return item
}

// sceneToContainerWithFiles builds the container using preloaded video files,
// so browse loops can batch-load files for all scenes at once instead of one
// query per scene.
func (me *contentDirectoryService) sceneToContainerWithFiles(ctx context.Context, scene models.Scene, parent string, host string, videoFiles []models.File) interface{} {
	c := make([]string, 0)
	for i := range scene.Cast {
		c = append(c, scene.Cast[i].Name)
	}

	if len(videoFiles) == 0 {
		return nil
	}

	iconURI := (&url.URL{
		Scheme: "http",
		Host:   host,
		Path:   iconPath,
		RawQuery: url.Values{
			"scene": {scene.SceneID},
			"c":     {"jpeg"},
		}.Encode(),
	}).String()

	// Object goes first
	obj := upnpav.Object{
		ID:          scene.SceneID,
		Restricted:  1,
		ParentID:    parent,
		Title:       strings.Join(c, ", ") + " - " + scene.Title + " _180_180x180_3dh_LR.mp4",
		Icon:        iconURI,
		AlbumArtURI: iconURI,
	}

	// Wrap up
	item := upnpav.Item{
		Object: obj,
		Res:    make([]upnpav.Resource, 0, 2),
	}

	file := videoFiles[0]
	mimeType := "video/mp4"

	item.Res = append(item.Res, upnpav.Resource{
		URL: (&url.URL{
			Scheme: "http",
			Host:   host,
			Path:   resPath,
			RawQuery: url.Values{
				"scene": {scene.SceneID},
			}.Encode(),
		}).String(),
		ProtocolInfo: fmt.Sprintf("http-get:*:%s:%s", mimeType, dlna.ContentFeatures{
			SupportRange: true,
		}.String(ctx)),
		Bitrate: uint(file.VideoBitRate),
		// Duration:   resDuration,
		Size: uint64(file.Size),
		// Resolution: resolution,
	})

	item.Res = append(item.Res, upnpav.Resource{
		URL:          iconURI,
		ProtocolInfo: "http-get:*:image/jpeg:DLNA.ORG_PN=JPEG_MED",
	})

	return item
}

// Returns all the upnpav objects in a directory.
func (me *contentDirectoryService) readContainer(ctx context.Context, o object, host, userAgent string) (ret []interface{}, err error) {
	sfis := sortableFileInfoSlice{
		// TODO(anacrolix): Dig up why this special cast was added.
		FoldersLast: strings.Contains(userAgent, `AwoX/1.1`),
	}
	sfis.fileInfoSlice, err = o.readDir()
	if err != nil {
		return
	}
	sort.Sort(sfis)
	for _, fi := range sfis.fileInfoSlice {
		child := object{path.Join(o.Path, fi.Name()), me.RootObjectPath}
		obj, err := me.cdsObjectToUpnpavObject(ctx, child, fi, host, userAgent)
		if err != nil {
			slog.ErrorContext(ctx, "error with object", "path", child.FilePath(), "error", err)
			continue
		}
		if obj != nil {
			ret = append(ret, obj)
		}
	}
	return
}

// ContentDirectory object from ObjectID.
func (me *contentDirectoryService) objectFromID(ctx context.Context, id string) (o object, err error) {
	o.Path, err = url.QueryUnescape(id)
	if err != nil {
		return
	}
	if o.Path == "0" {
		o.Path = "/"
	}
	// o.Path = path.Clean(o.Path)
	// if !path.IsAbs(o.Path) {
	// 	err = fmt.Errorf("bad ObjectID %v", o.Path)
	// 	return
	// }
	o.RootObjectPath = me.RootObjectPath

	return
}

func (me *contentDirectoryService) Handle(ctx context.Context, action string, argsXML []byte, r *http.Request) (map[string]string, error) {
	host := r.Host
	// userAgent := r.UserAgent()
	switch action {
	case "GetSystemUpdateID":
		return map[string]string{
			"Id": me.updateIDString(),
		}, nil
	case "GetSortCapabilities":
		return map[string]string{
			"SortCaps": "dc:title",
		}, nil
	case "Browse":
		var browse browse
		if err := xml.Unmarshal([]byte(argsXML), &browse); err != nil {
			return nil, err
		}

		obj, err := me.objectFromID(ctx, browse.ObjectID)
		if err != nil {
			return nil, upnp.Errorf(upnpav.NoSuchObjectErrorCode, "%s", err.Error())
		}

		switch browse.BrowseFlag {
		case "BrowseDirectChildren":
			// Read folder and return children
			// TODO: check if obj == 0 and return root objects
			// TODO: check if special path and return files

			var objs []interface{}

			if obj.IsRoot() {
				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "saved-searches",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "saved-searches",
				}})

				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "all",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "all",
				}})

				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "actors",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "actors",
				}})

				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "tags",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "tags",
				}})

				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "released",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "released",
				}})

				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "sites",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "sites",
				}})

				objs = append(objs, upnpav.Container{Object: upnpav.Object{
					ID:         "not-matched",
					Restricted: 1,
					ParentID:   "0",
					Class:      "object.container.storageFolder",
					Title:      "not-matched",
				}})
			}

			// All videos
			if obj.Path == "all" {
				var r models.RequestSceneList
				r.IsAccessible = optional.NewBool(true)
				data := models.QueryScenesFull(ctx, r)

				sceneIDs := make([]uint, 0, len(data.Scenes))
				for i := range data.Scenes {
					sceneIDs = append(sceneIDs, data.Scenes[i].ID)
				}
				filesByScene, _ := models.GetVideoFilesForScenes(ctx, sceneIDs)
				for i := range data.Scenes {
					objs = append(objs, me.sceneToContainerWithFiles(ctx, data.Scenes[i], "all", host, filesByScene[data.Scenes[i].ID]))
				}
			}

			// Saved searches
			if obj.Path == "saved-searches" {
				var savedPlaylists []models.Playlist
				db, _ := models.GetDB(ctx)
				db.Where("is_deo_enabled = ?", true).Order("ordering asc").Find(&savedPlaylists)

				for _, playlist := range savedPlaylists {
					objs = append(objs, upnpav.Container{Object: upnpav.Object{
						ID:         "saved-searches/" + strconv.Itoa(int(playlist.ID)),
						Restricted: 1,
						ParentID:   "saved-searches",
						Class:      "object.container.storageFolder",
						Title:      playlist.Name,
					}})
				}
			}

			if strings.HasPrefix(obj.Path, "saved-searches/") {
				id := strings.Split(obj.Path, "/")

				var savedPlaylist models.Playlist
				db, _ := models.GetDB(ctx)
				db.Where("id = ?", id[1]).First(&savedPlaylist)

				var r models.RequestSceneList
				if err := json.Unmarshal([]byte(savedPlaylist.SearchParams), &r); err == nil {
					r.IsAccessible = optional.NewBool(true)
					r.IsAvailable = optional.NewBool(true)
					data := models.QueryScenesFull(ctx, r)

					sceneIDs := make([]uint, 0, len(data.Scenes))
					for i := range data.Scenes {
						sceneIDs = append(sceneIDs, data.Scenes[i].ID)
					}
					filesByScene, _ := models.GetVideoFilesForScenes(ctx, sceneIDs)
					for i := range data.Scenes {
						objs = append(objs, me.sceneToContainerWithFiles(ctx, data.Scenes[i], "sites/"+id[1], host, filesByScene[data.Scenes[i].ID]))
					}
				}
			}

			// Sites
			if obj.Path == "sites" {
				data := models.GetDMSData(ctx)

				for i := range data.Sites {
					objs = append(objs, upnpav.Container{Object: upnpav.Object{
						ID:         "sites/" + data.Sites[i],
						Restricted: 1,
						ParentID:   "sites",
						Class:      "object.container.storageFolder",
						Title:      data.Sites[i],
					}})
				}
			}

			if strings.HasPrefix(obj.Path, "sites/") {
				id := strings.Split(obj.Path, "/")

				var r models.RequestSceneList
				r.IsAccessible = optional.NewBool(true)
				r.Sites = []optional.String{optional.NewString(id[1])}
				data := models.QueryScenesFull(ctx, r)

				sceneIDs := make([]uint, 0, len(data.Scenes))
				for i := range data.Scenes {
					sceneIDs = append(sceneIDs, data.Scenes[i].ID)
				}
				filesByScene, _ := models.GetVideoFilesForScenes(ctx, sceneIDs)
				for i := range data.Scenes {
					objs = append(objs, me.sceneToContainerWithFiles(ctx, data.Scenes[i], "sites/"+id[1], host, filesByScene[data.Scenes[i].ID]))
				}
			}

			// Tags
			if obj.Path == "tags" {
				data := models.GetDMSData(ctx)

				for i := range data.Tags {
					objs = append(objs, upnpav.Container{Object: upnpav.Object{
						ID:         "tags/" + data.Tags[i],
						Restricted: 1,
						ParentID:   "tags",
						Class:      "object.container.storageFolder",
						Title:      data.Tags[i],
					}})
				}
			}

			if strings.HasPrefix(obj.Path, "tags/") {
				id := strings.Split(obj.Path, "/")

				var r models.RequestSceneList
				r.IsAccessible = optional.NewBool(true)
				r.Tags = []optional.String{optional.NewString(id[1])}
				data := models.QueryScenesFull(ctx, r)

				sceneIDs := make([]uint, 0, len(data.Scenes))
				for i := range data.Scenes {
					sceneIDs = append(sceneIDs, data.Scenes[i].ID)
				}
				filesByScene, _ := models.GetVideoFilesForScenes(ctx, sceneIDs)
				for i := range data.Scenes {
					objs = append(objs, me.sceneToContainerWithFiles(ctx, data.Scenes[i], "tags/"+id[1], host, filesByScene[data.Scenes[i].ID]))
				}
			}

			// Actors
			if obj.Path == "actors" {
				data := models.GetDMSData(ctx)

				for i := range data.Actors {
					objs = append(objs, upnpav.Container{Object: upnpav.Object{
						ID:         "actors/" + data.Actors[i],
						Restricted: 1,
						ParentID:   "actors",
						Class:      "object.container.storageFolder",
						Title:      data.Actors[i],
					}})
				}
			}

			if strings.HasPrefix(obj.Path, "actors/") {
				id := strings.Split(obj.Path, "/")

				var r models.RequestSceneList
				r.IsAccessible = optional.NewBool(true)
				r.Cast = []optional.String{optional.NewString(id[1])}
				data := models.QueryScenesFull(ctx, r)

				sceneIDs := make([]uint, 0, len(data.Scenes))
				for i := range data.Scenes {
					sceneIDs = append(sceneIDs, data.Scenes[i].ID)
				}
				filesByScene, _ := models.GetVideoFilesForScenes(ctx, sceneIDs)
				for i := range data.Scenes {
					objs = append(objs, me.sceneToContainerWithFiles(ctx, data.Scenes[i], "actors/"+id[1], host, filesByScene[data.Scenes[i].ID]))
				}
			}

			// Release date
			if obj.Path == "released" {
				data := models.GetDMSData(ctx)

				for i := range data.ReleaseGroup {
					objs = append(objs, upnpav.Container{Object: upnpav.Object{
						ID:         "released/" + data.ReleaseGroup[i],
						Restricted: 1,
						ParentID:   "released",
						Class:      "object.container.storageFolder",
						Title:      data.ReleaseGroup[i],
					}})
				}
			}

			if strings.HasPrefix(obj.Path, "released/") {
				id := strings.Split(obj.Path, "/")

				var r models.RequestSceneList
				r.IsAccessible = optional.NewBool(true)
				r.Released = optional.NewString(id[1])
				data := models.QueryScenesFull(ctx, r)

				sceneIDs := make([]uint, 0, len(data.Scenes))
				for i := range data.Scenes {
					sceneIDs = append(sceneIDs, data.Scenes[i].ID)
				}
				filesByScene, _ := models.GetVideoFilesForScenes(ctx, sceneIDs)
				for i := range data.Scenes {
					objs = append(objs, me.sceneToContainerWithFiles(ctx, data.Scenes[i], "released/"+id[1], host, filesByScene[data.Scenes[i].ID]))
				}
			}

			// Unmatched
			if obj.Path == "not-matched" {
				var files []models.File
				db, _ := models.GetDB(ctx)
				db.Model(&files).Where("files.scene_id = 0").Find(&files)

				for i := range files {
					if _, err := os.Stat(filepath.Join(files[i].Path, files[i].Filename)); err == nil {
						objs = append(objs, me.xbaseFileToContainer(ctx, files[i], "unmatched", host))
					}
				}
			}

			// Honor the requested paging window; DLNA clients page through
			// large libraries with StartingIndex/RequestedCount.
			totalMatches := len(objs)
			start := browse.StartingIndex
			if start > totalMatches {
				start = totalMatches
			}
			end := totalMatches
			if browse.RequestedCount > 0 && start+browse.RequestedCount < end {
				end = start + browse.RequestedCount
			}
			objs = objs[start:end]

			result, err := xml.Marshal(objs)
			if err != nil {
				return nil, err
			}

			return map[string]string{
				"TotalMatches":   fmt.Sprint(totalMatches),
				"NumberReturned": fmt.Sprint(len(objs)),
				"Result":         didl_lite(ctx, string(result)),
				"UpdateID":       me.updateIDString(),
			}, nil
		// case "BrowseMetadata":
		// 	fileInfo, err := os.Stat(obj.FilePath())
		// 	if err != nil {
		// 		if os.IsNotExist(err) {
		// 			return nil, &upnp.Error{
		// 				Code: upnpav.NoSuchObjectErrorCode,
		// 				Desc: err.Error(),
		// 			}
		// 		}
		// 		return nil, err
		// 	}
		// 	upnp, err := me.cdsObjectToUpnpavObject(obj, fileInfo, host, userAgent)
		// 	if err != nil {
		// 		return nil, err
		// 	}
		// 	buf, err := xml.Marshal(upnp)
		// 	if err != nil {
		// 		return nil, err
		// 	}
		// 	return map[string]string{
		// 		"TotalMatches":   "1",
		// 		"NumberReturned": "1",
		// 		"Result":         didl_lite(func() string { return string(buf) }()),
		// 		"UpdateID":       me.updateIDString(),
		// 	}, nil
		default:
			return nil, upnp.Errorf(upnp.ArgumentValueInvalidErrorCode, "unhandled browse flag: %v", browse.BrowseFlag)
		}
	case "GetSearchCapabilities":
		return map[string]string{
			"SearchCaps": "",
		}, nil
	default:
		return nil, upnp.InvalidActionError
	}
}

// Returns the number of children this object has, such as for a container.
func (cds *contentDirectoryService) objectChildCount(ctx context.Context, me object) int {
	objs, err := cds.readContainer(ctx, me, "", "")
	if err != nil {
		slog.ErrorContext(ctx, "error reading container", "error", err)
	}
	return len(objs)
}

func (cds *contentDirectoryService) objectHasChildren(ctx context.Context, obj object) bool {
	return cds.objectChildCount(ctx, obj) != 0
}

// Represents a ContentDirectory object.
type object struct {
	Path           string // The cleaned, absolute path for the object relative to the server.
	RootObjectPath string
}

// Returns the actual local filesystem path for the object.
func (o *object) FilePath() string {
	return filepath.Join(o.RootObjectPath, filepath.FromSlash(o.Path))
}

// Returns the ObjectID for the object. This is used in various ContentDirectory actions.
func (o object) ID(ctx context.Context) string {
	if !path.IsAbs(o.Path) {
		slog.ErrorContext(ctx, "relative object path", "path", o.Path)
		panic(o.Path)
	}
	if len(o.Path) == 1 {
		return "0"
	}
	return url.QueryEscape(o.Path)
}

func (o *object) IsRoot() bool {
	return o.Path == "/"
}

// Returns the object's parent ObjectID. Fortunately it can be deduced from the
// ObjectID (for now).
func (o object) ParentID(ctx context.Context) string {
	if o.IsRoot() {
		return "-1"
	}
	o.Path = path.Dir(o.Path)
	return o.ID(ctx)
}

// This function exists rather than just calling os.(*File).Readdir because I
// want to stat(), not lstat() each entry.
func (o *object) readDir() (fis []os.FileInfo, err error) {
	dirPath := o.FilePath()
	dirFile, err := os.Open(dirPath)
	if err != nil {
		return
	}
	defer dirFile.Close()
	var dirContent []string
	dirContent, err = dirFile.Readdirnames(-1)
	if err != nil {
		return
	}
	fis = make([]os.FileInfo, 0, len(dirContent))
	for _, file := range dirContent {
		fi, err := os.Stat(filepath.Join(dirPath, file))
		if err != nil {
			continue
		}
		fis = append(fis, fi)
	}
	return
}

type sortableFileInfoSlice struct {
	fileInfoSlice []os.FileInfo
	FoldersLast   bool
}

func (me sortableFileInfoSlice) Len() int {
	return len(me.fileInfoSlice)
}

func (me sortableFileInfoSlice) Less(i, j int) bool {
	if me.fileInfoSlice[i].IsDir() && !me.fileInfoSlice[j].IsDir() {
		return !me.FoldersLast
	}
	if !me.fileInfoSlice[i].IsDir() && me.fileInfoSlice[j].IsDir() {
		return me.FoldersLast
	}
	return strings.ToLower(me.fileInfoSlice[i].Name()) < strings.ToLower(me.fileInfoSlice[j].Name())
}

func (me sortableFileInfoSlice) Swap(i, j int) {
	me.fileInfoSlice[i], me.fileInfoSlice[j] = me.fileInfoSlice[j], me.fileInfoSlice[i]
}
