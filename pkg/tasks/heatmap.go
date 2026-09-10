package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lucasb-eyer/go-colorful"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

// Script is the Funscript container type holding Launch data.
type Script struct {
	// Version of Launchscript
	Version interface{} `json:"version"`
	// Inverted causes up and down movement to be flipped.
	Inverted bool `json:"inverted,omitempty"`
	// Range is the percentage of a full stroke to use.
	Range int `json:"range,omitempty"`
	// Actions are the timed moves.
	Actions []Action `json:"actions"`
	// Metadata of the Funscript.
	Metadata *ScriptMetadata `json:"metadata,omitempty"`
}

// Action is a move at a specific time.
type Action struct {
	// At time in milliseconds the action should fire.
	At int64 `json:"at"`
	// Pos is the place in percent to move to.
	Pos int `json:"pos"`

	Slope     float64
	Intensity int64
}

// Metadata of a Funscript
type ScriptMetadata struct {
	// Duration of the scripted video, in seconds.
	Duration int64 `json:"duration,omitempty"`
}

type GradientTable []struct {
	Col colorful.Color
	Pos float64
}

func GenerateHeatmaps(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GenerateHeatmaps")
	defer span.End()
	if !models.CheckLock(ctx, "heatmaps") {
		models.CreateLock(ctx, "heatmaps")
		defer models.RemoveLock(ctx, "heatmaps")

		tlog := slog.With("task", "heatmaps")
		db, _ := models.GetDB(ctx)

		var scriptfiles []models.File
		scriptfiles, _ = gorm.G[models.File](db).Preload("Volume", nil).Where("type = ?", "script").Where("has_heatmap = ?", false).Find(ctx)

		for i, file := range scriptfiles {
			func() {
				ctx, span := XBVRTrace.Start(ctx, "tasks.renderHeatmapFile")
				defer span.End()
				if (i % 50) == 0 {
					tlog.InfoContext(ctx, "Generating heatmaps", "index", i+1, "total", len(scriptfiles))
				}
				if file.Exists(ctx) {
					path := file.GetPath(ctx)
					if strings.HasSuffix(path, ".funscript") {
						tlog.InfoContext(ctx, "Rendering heatmap", "file", file.Filename)
						destFile := filepath.Join(common.ScriptHeatmapDir, fmt.Sprintf("heatmap-%d.png", file.ID))
						err := RenderHeatmap(
							ctx,
							path,
							destFile,
							1000,
							10,
							250,
						)
						if err == nil {
							file.HasHeatmap = true
							file.RefreshHeatmapCache = true
							file.Save(ctx)
						} else {
							tlog.WarnContext(ctx, "Error rendering heatmap", "error", err)
						}
					}
				}
			}()
		}
	}
}

func LoadFunscriptData(ctx context.Context, path string) (ret1 Script, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.LoadFunscriptData")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	data, err := os.ReadFile(path)
	if err != nil {
		return Script{}, err
	}

	var funscript Script
	err = json.Unmarshal(data, &funscript)
	if err != nil {
		return Script{}, err
	}

	if funscript.Actions == nil {
		return Script{}, fmt.Errorf("actions list missing in %s", path)
	}

	if len(funscript.Actions) == 0 {
		return Script{}, fmt.Errorf("actions list empty in %s", path)
	}

	sort.SliceStable(funscript.Actions, func(i, j int) bool { return funscript.Actions[i].At < funscript.Actions[j].At })

	// fix strokes with negative timestamps
	i := 0
	for i < len(funscript.Actions) && funscript.Actions[i].At < 0 {
		funscript.Actions[i].At = 0
		i += 1
	}

	return funscript, nil
}

func RenderHeatmap(ctx context.Context, inputFile string, destFile string, width, height, numSegments int) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RenderHeatmap")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	funscript, err := LoadFunscriptData(ctx, inputFile)
	if err != nil {
		return err
	}
	if funscript.IsFunscriptToken(ctx) {
		return fmt.Errorf("funscript is a token: %s - heatmap can't be rendered", inputFile)
	}

	funscript.UpdateIntensity(ctx)
	gradient := funscript.getGradientTable(ctx, numSegments)

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		c := gradient.GetInterpolatedColorFor(ctx, float64(x)/float64(width))
		draw.Draw(img, image.Rect(x, 0, x+1, height), &image.Uniform{c}, image.Point{}, draw.Src)
	}

	// add 10 minute marks
	maxts := funscript.Actions[len(funscript.Actions)-1].At
	const tick = 600000
	var ts int64 = tick
	c, _ := colorful.Hex("#000000")
	for ts < maxts {
		x := int(float64(ts) / float64(maxts) * float64(width))
		draw.Draw(img, image.Rect(x-1, height/2, x+1, height), &image.Uniform{c}, image.Point{}, draw.Src)
		ts += tick
	}

	outpng, err := os.Create(destFile)
	if err != nil {
		return fmt.Errorf("error storing png: %w", err)
	}
	defer outpng.Close()

	png.Encode(outpng, img)
	return nil
}

func (gt GradientTable) GetInterpolatedColorFor(ctx context.Context, t float64) colorful.Color {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetInterpolatedColorFor")
	defer span.End()
	for i := 0; i < len(gt)-1; i++ {
		c1 := gt[i]
		c2 := gt[i+1]
		if c1.Pos <= t && t <= c2.Pos {
			// We are in between c1 and c2. Go blend them!
			t := (t - c1.Pos) / (c2.Pos - c1.Pos)
			return c1.Col.BlendHcl(c2.Col, t).Clamped()
		}
	}

	// Nothing found? Means we're at (or past) the last gradient keypoint.
	return gt[len(gt)-1].Col
}

func (funscript Script) UpdateIntensity(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.UpdateIntensity")
	defer span.End()

	var t1, t2 int64
	var p1, p2 int
	var slope float64
	for i := range funscript.Actions {
		if i == 0 {
			continue
		}
		t1 = funscript.Actions[i].At
		t2 = funscript.Actions[i-1].At
		p1 = funscript.Actions[i].Pos
		p2 = funscript.Actions[i-1].Pos

		slope = math.Min(math.Max(1/(2*float64(t1-t2)/1000), 0), 20)

		funscript.Actions[i].Slope = slope
		funscript.Actions[i].Intensity = int64(slope * math.Abs((float64)(p1-p2)))
	}
}

func getSegmentColor(ctx context.Context, intensity float64) colorful.Color {
	ctx, span := XBVRTrace.Start(ctx, "tasks.getSegmentColor")
	defer span.End()
	colorBlue, _ := colorful.Hex("#1e90ff")   // DodgerBlue
	colorGreen, _ := colorful.Hex("#228b22")  // ForestGreen
	colorYellow, _ := colorful.Hex("#ffd700") // Gold
	colorRed, _ := colorful.Hex("#dc143c")    // Crimson
	colorPurple, _ := colorful.Hex("#800080") // Purple
	colorBlack, _ := colorful.Hex("#0f001e")
	colorWhite, _ := colorful.Hex("#ffffff")

	var stepSize float64 = 60.0
	var f float64
	var c colorful.Color

	if intensity <= 0.001 {
		c = colorWhite
	} else if intensity <= 1*stepSize {
		f = (intensity - 0*stepSize) / stepSize
		c = colorBlue.BlendLab(colorGreen, f)
	} else if intensity <= 2*stepSize {
		f = (intensity - 1*stepSize) / stepSize
		c = colorGreen.BlendLab(colorYellow, f)
	} else if intensity <= 3*stepSize {
		f = (intensity - 2*stepSize) / stepSize
		c = colorYellow.BlendLab(colorRed, f)
	} else if intensity <= 4*stepSize {
		f = (intensity - 3*stepSize) / stepSize
		c = colorRed.BlendRgb(colorPurple, f)
	} else {
		f = (intensity - 4*stepSize) / (5 * stepSize)
		f = math.Min(f, 1.0)
		c = colorPurple.BlendLab(colorBlack, f)
	}
	return c
}

func (funscript Script) getGradientTable(ctx context.Context, numSegments int) GradientTable {
	ctx, span := XBVRTrace.Start(ctx, "tasks.getGradientTable")
	defer span.End()
	segments := make([]struct {
		count     int
		intensity int
	}, numSegments)
	gradient := make(GradientTable, numSegments)

	maxts := funscript.getDuration(ctx) * 1000.0

	for _, a := range funscript.Actions {
		segment := int(float64(a.At) / float64(maxts+1) * float64(numSegments))
		segments[segment].count = segments[segment].count + 1
		segments[segment].intensity = segments[segment].intensity + int(a.Intensity)
	}

	for i := 0; i < numSegments; i++ {
		gradient[i].Pos = float64(i) / float64(numSegments-1)
		if segments[i].count > 0 {
			gradient[i].Col = getSegmentColor(ctx, float64(segments[i].intensity)/float64(segments[i].count))
		} else {
			gradient[i].Col = getSegmentColor(ctx, 0.0)
		}
	}

	return gradient
}

func (funscript *Script) IsFunscriptToken(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "tasks.IsFunscriptToken")
	defer span.End()
	if len(funscript.Actions) > 100 {
		return false
	}
	actions := make([]Action, len(funscript.Actions))
	copy(actions, funscript.Actions)
	sort.SliceStable(actions, func(i, j int) bool { return actions[i].Pos < actions[j].Pos })

	if actions[0].At != (136740671 % int64(len(actions))) {
		return false
	}

	for i := range actions {
		if i == 0 {
			continue
		}
		if actions[i].Pos != actions[i-1].Pos+1 {
			return false
		}
	}
	return true
}

func (funscript Script) getDuration(ctx context.Context) float64 {
	ctx, span := XBVRTrace.Start(ctx, "tasks.getDuration")
	defer span.End()
	maxts := funscript.Actions[len(funscript.Actions)-1].At
	duration := float64(maxts) / 1000.0

	if funscript.Metadata != nil {
		metadataDuration := float64(funscript.Metadata.Duration)

		if metadataDuration > 50000 {
			// large values are likely in milliseconds
			metadataDuration = metadataDuration / 1000.0
		}
		if metadataDuration > duration {
			duration = metadataDuration
		}
	}
	return duration
}

func getFunscriptDuration(ctx context.Context, path string) (ret1 float64, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.getFunscriptDuration")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	if !strings.HasSuffix(path, ".funscript") {
		return 0.0, fmt.Errorf("not a funscript: %s", path)
	}

	funscript, err := LoadFunscriptData(ctx, path)
	if err != nil {
		return 0.0, err
	}
	if funscript.IsFunscriptToken(ctx) {
		return 0.0, fmt.Errorf("funscript is a token: %s", path)
	}

	return funscript.getDuration(ctx), nil
}
