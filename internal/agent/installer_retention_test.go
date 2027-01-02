package agent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

func mkVersionDirs(t *testing.T, base string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.MkdirAll(filepath.Join(base, n), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, n, "bin"), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPruneOldVersionsKeepsCurrentAndPrev(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "singbox")
	mkVersionDirs(t, base, "1.14.3", "1.14.9", "1.14.10", "1.14.11", "1.14.12.tmp", "1.14.8.old")
	if err := os.Symlink("1.14.11", filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	inst := &Installer{Dir: dir}
	removed, errs := inst.PruneOldVersions(model.CoreSingbox, "1.14.11", "1.14.10")
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	if !slices.Equal(removed, []string{"1.14.3", "1.14.9"}) {
		t.Fatalf("removed = %v", removed)
	}
	for _, keep := range []string{"1.14.10", "1.14.11", "1.14.12.tmp", "1.14.8.old", "current"} {
		if _, err := os.Lstat(filepath.Join(base, keep)); err != nil {
			t.Fatalf("%s should survive: %v", keep, err)
		}
	}
}

func TestPruneOldVersionsKeepsCurrentSymlinkTarget(t *testing.T) {
	// Rollback in flight: desired/prev name other versions, but
	// "current" still points at the running one — never delete it.
	dir := t.TempDir()
	base := filepath.Join(dir, "xray")
	mkVersionDirs(t, base, "26.10.31", "26.11.9", "26.12.22")
	if err := os.Symlink("26.11.9", filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	inst := &Installer{Dir: dir}
	removed, errs := inst.PruneOldVersions(model.CoreXray, "v26.12.22", "system")
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	if !slices.Equal(removed, []string{"26.10.31"}) {
		t.Fatalf("removed = %v", removed)
	}
	if _, err := os.Stat(filepath.Join(base, "26.11.9")); err != nil {
		t.Fatalf("current target deleted: %v", err)
	}
}

func TestPruneOldVersionsEmptyVersionKeepsDefault(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "forwarder")
	mkVersionDirs(t, base, "default", "2.9.5", "2.9.6")
	inst := &Installer{Dir: dir}
	removed, _ := inst.PruneOldVersions(model.CoreForwarder, "", "")
	if !slices.Equal(removed, []string{"2.9.5", "2.9.6"}) {
		t.Fatalf("removed = %v", removed)
	}
}

func TestPruneOldVersionsMissingDirAndNil(t *testing.T) {
	inst := &Installer{Dir: t.TempDir()}
	if removed, errs := inst.PruneOldVersions(model.CoreGost, "3.3.3"); removed != nil || errs != nil {
		t.Fatalf("missing dir: removed=%v errs=%v", removed, errs)
	}
	var nilInst *Installer
	if removed, errs := nilInst.PruneOldVersions(model.CoreGost, "3.3.3"); removed != nil || errs != nil {
		t.Fatalf("nil installer: removed=%v errs=%v", removed, errs)
	}
}
