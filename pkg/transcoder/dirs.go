package transcoder

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"unicode"

	. "github.com/xbapps/xbvr/pkg/otel"
)

// DirectoryMap rewrites paths between the XBVR host and this transcoder.
// Each entry is "<dir on xbvr>=<dir on transcoder>". A payload path that is
// the mapped directory or a child of it is rewritten; the inverse rewrite is
// applied to paths reported back to XBVR. Either side may be a Windows path
// (drive letter or UNC) or a POSIX path, independent of the OS this process
// is running on.
type DirectoryMap struct {
	mappings []dirMapping
}

type dirMapping struct {
	xbvr  parsedPath
	local parsedPath
}

type pathStyle int

const (
	stylePOSIX pathStyle = iota
	styleWindows
)

type parsedPath struct {
	style pathStyle
	vol   string
	segs  []string
	abs   bool
}

// Set implements flag.Value so -directory can be repeated.
func (m *DirectoryMap) Set(spec string) error {
	entry, err := parseDirectorySpec(spec)
	if err != nil {
		return err
	}
	m.mappings = append(m.mappings, entry)
	return nil
}

// String lists the mappings in flag form.
func (m DirectoryMap) String() string {
	parts := make([]string, len(m.mappings))
	for i, entry := range m.mappings {
		parts[i] = entry.xbvr.format(nil) + "=" + entry.local.format(nil)
	}
	return strings.Join(parts, ", ")
}

// ToLocal rewrites an XBVR path onto this machine. An unmapped path is returned unchanged.
func (m DirectoryMap) ToLocal(path string) string {
	return m.translate(path, true)
}

// ToXBVR rewrites a path on this machine back into the XBVR form. An unmapped path is returned unchanged.
func (m DirectoryMap) ToXBVR(path string) string {
	return m.translate(path, false)
}

// Parent returns the directory containing path, using that path's own style
// so a Windows path stays a Windows path on any OS.
func Parent(path string) string {
	p := parsePath(path)
	if len(p.segs) == 0 {
		return p.format(nil)
	}
	p.segs = p.segs[:len(p.segs)-1]
	return p.format(nil)
}

// WarnIfMissing logs a warning when path is not on this machine. Missing
// payload paths are usually a mount that has no -directory mapping.
func WarnIfMissing(ctx context.Context, kind, localPath, xbvrPath string) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.WarnIfMissing")
	defer span.End()
	if localPath == "" {
		return
	}
	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		return
	}
	slog.WarnContext(ctx, "Transcode payload path does not exist; a -directory mapping is likely required",
		"kind", kind,
		"path", localPath,
		"xbvr_path", xbvrPath,
		"flag", "-directory <dir on xbvr>=<dir on transcoder>",
	)
}

func (m DirectoryMap) translate(path string, toLocal bool) string {
	if path == "" || len(m.mappings) == 0 {
		return path
	}
	bestLen := -1
	bestIdx := -1
	var rest []string
	for i, entry := range m.mappings {
		prefix := entry.xbvr
		if !toLocal {
			prefix = entry.local
		}
		remainder, ok := prefix.remainder(path)
		if !ok {
			continue
		}
		if n := len(prefix.segs); n > bestLen || (n == bestLen && i > bestIdx) {
			bestLen = n
			bestIdx = i
			rest = remainder
		}
	}
	if bestIdx < 0 {
		return path
	}
	dest := m.mappings[bestIdx].local
	if !toLocal {
		dest = m.mappings[bestIdx].xbvr
	}
	return dest.format(rest)
}

func parseDirectorySpec(spec string) (dirMapping, error) {
	xbvr, local, ok := strings.Cut(spec, "=")
	xbvr = strings.TrimSpace(xbvr)
	local = strings.TrimSpace(local)
	if !ok || xbvr == "" || local == "" {
		return dirMapping{}, fmt.Errorf("directory mapping must be <dir on xbvr>=<dir on transcoder>, got %q", spec)
	}
	return dirMapping{xbvr: parsePath(xbvr), local: parsePath(local)}, nil
}

func (p parsedPath) remainder(path string) ([]string, bool) {
	q := parsePath(path)
	if q.style != p.style || q.abs != p.abs || !volumeEqual(p, q) {
		return nil, false
	}
	if len(q.segs) < len(p.segs) {
		return nil, false
	}
	for i, seg := range p.segs {
		if !segmentEqual(p.style, seg, q.segs[i]) {
			return nil, false
		}
	}
	return q.segs[len(p.segs):], true
}

func (p parsedPath) format(rest []string) string {
	segs := make([]string, 0, len(p.segs)+len(rest))
	segs = append(segs, p.segs...)
	segs = append(segs, rest...)
	switch p.style {
	case styleWindows:
		if strings.HasPrefix(p.vol, `\\`) {
			base := strings.TrimRight(p.vol, `\`)
			if len(segs) == 0 {
				return base
			}
			return base + `\` + strings.Join(segs, `\`)
		}
		if p.vol != "" {
			if len(segs) == 0 {
				return p.vol + `\`
			}
			return p.vol + `\` + strings.Join(segs, `\`)
		}
		if p.abs {
			if len(segs) == 0 {
				return `\`
			}
			return `\` + strings.Join(segs, `\`)
		}
		return strings.Join(segs, `\`)
	default:
		if p.abs {
			if len(segs) == 0 {
				return "/"
			}
			return "/" + strings.Join(segs, "/")
		}
		return strings.Join(segs, "/")
	}
}

func parsePath(p string) parsedPath {
	p = strings.TrimSpace(p)
	if unc, ok := uncPath(p); ok {
		return unc
	}
	if len(p) >= 2 && isLetter(rune(p[0])) && p[1] == ':' {
		rest := ""
		if len(p) > 2 {
			rest = p[2:]
		}
		rest = trimOneSide(rest, `/\`)
		return parsedPath{
			style: styleWindows,
			vol:   p[:2],
			segs:  splitSep(rest, `/\`),
			abs:   true,
		}
	}
	if strings.Contains(p, `\`) {
		abs := strings.HasPrefix(p, `\`)
		body := trimOneSide(p, `\`)
		return parsedPath{style: styleWindows, segs: splitSep(body, `\`), abs: abs}
	}
	return parsedPath{
		style: stylePOSIX,
		segs:  splitSep(p, `/`),
		abs:   strings.HasPrefix(p, `/`),
	}
}

func uncPath(p string) (parsedPath, bool) {
	slash := ""
	switch {
	case strings.HasPrefix(p, `\\`):
		slash = `\`
	case strings.HasPrefix(p, `//`):
		slash = `/`
	default:
		return parsedPath{}, false
	}
	body := strings.TrimLeft(p, slash)
	body = strings.TrimRight(body, slash)
	parts := splitSep(body, slash)
	pp := parsedPath{style: styleWindows, abs: true}
	switch len(parts) {
	case 0:
		pp.vol = `\\`
	case 1:
		pp.vol = `\\` + parts[0]
	default:
		pp.vol = `\\` + parts[0] + `\` + parts[1]
		pp.segs = parts[2:]
	}
	return pp, true
}

func volumeEqual(a, b parsedPath) bool {
	if a.style != styleWindows {
		return a.vol == b.vol
	}
	return strings.EqualFold(strings.ReplaceAll(a.vol, `/`, `\`), strings.ReplaceAll(b.vol, `/`, `\`))
}

func segmentEqual(style pathStyle, a, b string) bool {
	if style == styleWindows {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func splitSep(p, seps string) []string {
	if p == "" {
		return nil
	}
	var segs []string
	for _, part := range strings.FieldsFunc(p, func(r rune) bool {
		return strings.ContainsRune(seps, r)
	}) {
		if part != "" {
			segs = append(segs, part)
		}
	}
	return segs
}

// trimOneSide drops a trailing separator but keeps a root (`/` or `\`).
func trimOneSide(p, seps string) string {
	for len(p) > 1 && strings.ContainsRune(seps, rune(p[len(p)-1])) {
		p = p[:len(p)-1]
	}
	return p
}

func isLetter(r rune) bool {
	return unicode.IsLetter(r) && r <= unicode.MaxASCII
}
