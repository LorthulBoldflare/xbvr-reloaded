package transcoder

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestToolFileNamesUseExeOnWindows(t *testing.T) {
	got := toolFileNames("windows", "ffmpeg")
	if len(got) == 0 || got[0] != "ffmpeg.exe" {
		t.Fatalf("windows ffmpeg names: %v", got)
	}
	if toolFileNames("linux", "ffmpeg")[0] != "ffmpeg" {
		t.Fatal("linux name should stay unsuffixed")
	}
}

func TestResolveToolPrefersPATH(t *testing.T) {
	pathDir := t.TempDir()
	beside := t.TempDir()
	name := toolFileNames(runtime.GOOS, "ffmpeg")[0]
	want := filepath.Join(pathDir, name)
	if err := os.WriteFile(want, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beside, name), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := executableDir
	executableDir = func() (string, error) { return beside, nil }
	t.Cleanup(func() { executableDir = orig })
	t.Setenv("PATH", pathDir)

	got, err := resolveTool(context.Background(), "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestResolveToolFindsBinaryBesideExecutable(t *testing.T) {
	beside := t.TempDir()
	name := toolFileNames(runtime.GOOS, "ffmpeg")[0]
	want := filepath.Join(beside, name)
	if err := os.WriteFile(want, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := executableDir
	executableDir = func() (string, error) { return beside, nil }
	t.Cleanup(func() { executableDir = orig })
	t.Setenv("PATH", t.TempDir())

	got, err := resolveTool(context.Background(), "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
