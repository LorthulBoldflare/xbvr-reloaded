package transcoder

import (
	"bytes"
	"context"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirectoryMapRewritesChildren(t *testing.T) {
	var m DirectoryMap
	if err := m.Set(`/mnt/library=/data/library`); err != nil {
		t.Fatal(err)
	}
	got := m.ToLocal(`/mnt/library/Studio/scene.mp4`)
	if got != `/data/library/Studio/scene.mp4` {
		t.Fatalf("to local: %s", got)
	}
	back := m.ToXBVR(got)
	if back != `/mnt/library/Studio/scene.mp4` {
		t.Fatalf("back to xbvr: %s", back)
	}
	if m.ToLocal(`/mnt/library2/scene.mp4`) != `/mnt/library2/scene.mp4` {
		t.Fatal("string prefix must not match a sibling directory")
	}
	if m.ToLocal(`/mnt/other/scene.mp4`) != `/mnt/other/scene.mp4` {
		t.Fatal("unmapped path changed")
	}
}

func TestDirectoryMapWindowsEitherSide(t *testing.T) {
	cases := []struct {
		spec  string
		xbvr  string
		local string
		back  string
	}{
		{`E:\Media\VR=/data/vr`, `E:\Media\VR\Studio\scene.mp4`, `/data/vr/Studio/scene.mp4`, `E:\Media\VR\Studio\scene.mp4`},
		{`E:\Media\VR=/data/vr`, `e:/media/vr/Studio/scene.mp4`, `/data/vr/Studio/scene.mp4`, `E:\Media\VR\Studio\scene.mp4`},
		{`/mnt/nas=D:\Library`, `/mnt/nas/Studio/scene.mp4`, `D:\Library\Studio\scene.mp4`, `/mnt/nas/Studio/scene.mp4`},
		{`C:\Library=Z:\Library`, `C:\Library\a\b.mp4`, `Z:\Library\a\b.mp4`, `C:\Library\a\b.mp4`},
		{`C:/Library=Z:/Library`, `c:\library\a\b.mp4`, `Z:\Library\a\b.mp4`, `C:\Library\a\b.mp4`},
		{`\\nas\share\videos=E:\videos`, `\\nas\share\videos\a.mp4`, `E:\videos\a.mp4`, `\\nas\share\videos\a.mp4`},
		{`//nas/share/videos=E:\videos`, `\\NAS\Share\videos\Sub\a.mp4`, `E:\videos\Sub\a.mp4`, `\\nas\share\videos\Sub\a.mp4`},
	}
	for _, tc := range cases {
		var m DirectoryMap
		if err := m.Set(tc.spec); err != nil {
			t.Fatal(err)
		}
		if got := m.ToLocal(tc.xbvr); got != tc.local {
			t.Errorf("ToLocal(%q) with %q = %q, want %q", tc.xbvr, tc.spec, got, tc.local)
		}
		if got := m.ToXBVR(tc.local); got != tc.back {
			t.Errorf("ToXBVR(%q) with %q = %q, want %q", tc.local, tc.spec, got, tc.back)
		}
	}
}

func TestDirectoryMapRoundTripUsesMappingSpelling(t *testing.T) {
	var m DirectoryMap
	if err := m.Set(`E:\Media=/srv/media`); err != nil {
		t.Fatal(err)
	}
	local := m.ToLocal(`E:\Media\Studio\scene.mp4`)
	if local != `/srv/media/Studio/scene.mp4` {
		t.Fatalf("local: %s", local)
	}
	if back := m.ToXBVR(local); back != `E:\Media\Studio\scene.mp4` {
		t.Fatalf("reported path: %s", back)
	}
	// Case-insensitive match still maps; the report uses the mapping's spelling.
	local = m.ToLocal(`e:/media/Studio/scene.mp4`)
	if back := m.ToXBVR(local); back != `E:\Media\Studio\scene.mp4` {
		t.Fatalf("reported spelling: %s", back)
	}
}

func TestDirectoryMapLongestPrefixWins(t *testing.T) {
	var m DirectoryMap
	if err := m.Set(`/mnt=/data`); err != nil {
		t.Fatal(err)
	}
	if err := m.Set(`/mnt/special=/fast/special`); err != nil {
		t.Fatal(err)
	}
	if got := m.ToLocal(`/mnt/special/a.mp4`); got != `/fast/special/a.mp4` {
		t.Fatalf("specific: %s", got)
	}
	if got := m.ToLocal(`/mnt/other/a.mp4`); got != `/data/other/a.mp4` {
		t.Fatalf("broad: %s", got)
	}
	if got := m.ToXBVR(`/fast/special/a.mp4`); got != `/mnt/special/a.mp4` {
		t.Fatalf("reverse specific: %s", got)
	}
}

func TestDirectoryMapTrailingSlashAndRoot(t *testing.T) {
	var m DirectoryMap
	if err := m.Set(`/mnt/library/=/data/library/`); err != nil {
		t.Fatal(err)
	}
	if got := m.ToLocal(`/mnt/library`); got != `/data/library` {
		t.Fatalf("directory itself: %s", got)
	}
	if got := m.ToLocal(`/mnt/library/a.mp4`); got != `/data/library/a.mp4` {
		t.Fatalf("child: %s", got)
	}
	if Parent(`/mnt/library/a.mp4`) != `/mnt/library` {
		t.Fatalf("parent: %s", Parent(`/mnt/library/a.mp4`))
	}
	if Parent(`D:\Library\a.mp4`) != `D:\Library` {
		t.Fatalf("windows parent: %s", Parent(`D:\Library\a.mp4`))
	}
	if Parent(`D:\a.mp4`) != `D:\` {
		t.Fatalf("drive parent: %s", Parent(`D:\a.mp4`))
	}
}

func TestDirectoryFlagRepeatable(t *testing.T) {
	var m DirectoryMap
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.Var(&m, "directory", "map")
	err := fs.Parse([]string{
		"-directory", `C:\Library=D:\Library`,
		"-directory", `/mnt/other=/data/other`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.ToLocal(`C:\Library\a\b.mp4`); got != `D:\Library\a\b.mp4` {
		t.Fatalf("windows: %s", got)
	}
	if got := m.ToXBVR(`/data/other/x.mp4`); got != `/mnt/other/x.mp4` {
		t.Fatalf("posix reverse: %s", got)
	}
}

func TestDirectorySpecRejected(t *testing.T) {
	var m DirectoryMap
	for _, spec := range []string{"", "noleft", "=onlyright", "onlyleft=", " = "} {
		if err := m.Set(spec); err == nil {
			t.Errorf("accepted %q", spec)
		}
	}
}

func TestWarnIfMissing(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	missing := filepath.Join(t.TempDir(), "nope.mp4")
	WarnIfMissing(context.Background(), "source file", missing, `D:\lib\nope.mp4`)
	if !strings.Contains(buf.String(), "directory mapping") {
		t.Fatalf("warning missing: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `D:\lib\nope.mp4`) {
		t.Fatalf("xbvr path missing from warning: %s", buf.String())
	}

	buf.Reset()
	existing := filepath.Join(t.TempDir(), "ok.mp4")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	WarnIfMissing(context.Background(), "source file", existing, existing)
	if buf.Len() != 0 {
		t.Fatalf("warned for an existing file: %s", buf.String())
	}
}
