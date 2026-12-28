package dialogs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/tuikit/loop"
)

func TestNativePickerUsable(t *testing.T) {
	for _, tc := range []struct {
		goos string
		env  map[string]string
		want bool
	}{
		{"windows", nil, true},
		{"windows", map[string]string{"SESSIONNAME": "Services"}, false},
		{"windows", map[string]string{"SSH_CONNECTION": "1 2 3 4"}, false},
		{"darwin", nil, true},
		{"darwin", map[string]string{"SSH_TTY": "/dev/ttys001"}, false},
		{"linux", nil, false},
		{"linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, true},
		{"linux", map[string]string{"DISPLAY": ":0"}, true},
		{"linux", map[string]string{"DISPLAY": ":0", "SSH_CONNECTION": "1 2 3 4"}, false},
		{"linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0", "SSH_TTY": "/dev/pts/1"}, false},
		{"linux", map[string]string{"DISPLAY": "localhost:10.0", "SSH_CONNECTION": "1 2 3 4"}, true},
	} {
		if got := nativePickerUsable(tc.goos, func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%s %v: usable=%v, want %v", tc.goos, tc.env, got, tc.want)
		}
	}
}

func TestNativePickerResult(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scripts")
	for _, tc := range []struct {
		goos           string
		code           int
		stdout, stderr string
		path           string
		available      bool
	}{
		{"windows", 0, dir + "\r\n", "", dir, true},
		{"darwin", 0, dir + string(filepath.Separator) + "\n", "", dir, true},
		{"linux", 0, dir + "/a.sql\n" + dir + "/b.sql\n", "", filepath.Join(dir, "a.sql") + "|" + filepath.Join(dir, "b.sql"), true},
		{"darwin", 0, "\n", "", "", true},
		{"darwin", 1, "", "execution error", "", false},
		{"windows", 1, "", "", "", true},
		{"linux", 1, "", "Gtk-WARNING: theme parsing error", "", true},
		{"linux", 1, "", "Gtk-WARNING: cannot open display: :9", "", false},
		{"windows", 2, "", "", "", false},
		{"linux", -1, "", "", "", false},
	} {
		paths, available := nativePickerResult(tc.goos, tc.code, tc.stdout, tc.stderr)
		path := strings.Join(paths, "|")
		if path != tc.path || available != tc.available {
			t.Errorf("%s exit %d %q: (%q, %v), want (%q, %v)", tc.goos, tc.code, tc.stderr, path, available, tc.path, tc.available)
		}
	}
}

// stubNativePicker replaces the desktop picker for one test.
func stubNativePicker(t *testing.T, ready bool, pick func(nativePick) ([]string, bool)) {
	t.Helper()
	oldReady, oldPick := nativePickerReady, pickNative
	nativePickerReady, pickNative = func() bool { return ready }, pick
	t.Cleanup(func() { nativePickerReady, pickNative = oldReady, oldPick })
}

// nativeShows is every ShowNative* method, its mode and the choice it reports.
var nativeShows = []struct {
	name  string
	mode  FileDialogMode
	multi bool
	show  func(d *FileDialog, r *loop.Runner, start string, chosen *[]string, wanted func() bool) bool
}{
	{"folder", FileDialogFolder, false, func(d *FileDialog, r *loop.Runner, start string, chosen *[]string, wanted func() bool) bool {
		return d.ShowNativeFolder(r, "T", start, func(p string) { *chosen = []string{p} }, wanted)
	}},
	{"open", FileDialogOpen, false, func(d *FileDialog, r *loop.Runner, start string, chosen *[]string, wanted func() bool) bool {
		return d.ShowNativeOpen(r, "T", start, func(p string) { *chosen = []string{p} }, wanted)
	}},
	{"multi", FileDialogOpen, true, func(d *FileDialog, r *loop.Runner, start string, chosen *[]string, wanted func() bool) bool {
		return d.ShowNativeOpenMulti(r, "T", start, func(p []string) { *chosen = p }, wanted)
	}},
	{"save", FileDialogSave, false, func(d *FileDialog, r *loop.Runner, start string, chosen *[]string, wanted func() bool) bool {
		return d.ShowNativeSave(r, "T", start, func(p string) { *chosen = []string{p} }, wanted)
	}},
}

// Each ShowNative* runs one picker at a time and posts its outcome: a choice to
// onChoose, a failed picker to this dialog in the same mode, nothing on a
// cancel or once unwanted.
func TestShowNative(t *testing.T) {
	for _, m := range nativeShows {
		t.Run(m.name, func(t *testing.T) {
			d, dir := newTestFileDialog(t)
			release := make(chan struct{})
			var paths []string
			var available bool
			stubNativePicker(t, true, func(p nativePick) ([]string, bool) {
				<-release
				if p.mode != m.mode || p.multi != m.multi || p.startPath != dir {
					t.Errorf("asked for %+v", p)
				}
				return paths, available
			})
			// Never reached: the desktop's picker has asked already.
			d.OnConfirmOverwrite = func(string, func()) { t.Error("asked about an overwrite again") }
			posted := make(chan func(), 1)
			r := &loop.Runner{Post: func(fn func()) { posted <- fn }}
			picked := []string{filepath.Join(dir, "main.go")}
			if m.multi {
				picked = append(picked, filepath.Join(dir, "README.md"))
			}
			for _, tc := range []struct {
				paths     []string
				available bool
				wanted    bool
				chosen    []string
				fallback  bool
			}{
				{picked, true, true, picked, false},
				{nil, true, true, nil, false},
				{nil, false, true, nil, true},
				{picked, true, false, nil, false},
				{nil, false, false, nil, false},
			} {
				d.Hide()
				var chosen []string
				paths, available = tc.paths, tc.available
				show := func() bool { return m.show(d, r, dir, &chosen, func() bool { return tc.wanted }) }
				if !show() || show() {
					t.Fatal("want the first call to start a picker and a second, while it is up, to do nothing")
				}
				release <- struct{}{}
				(<-posted)()
				if !slices.Equal(chosen, tc.chosen) || d.Visible() != tc.fallback || d.nativePending {
					t.Errorf("%+v: chosen=%q, fallback shown=%v, pending=%v", tc, chosen, d.Visible(), d.nativePending)
				}
				if tc.fallback && (d.mode != m.mode || d.multi() != m.multi) {
					t.Errorf("fell back to mode %v, multi %v", d.mode, d.multi())
				}
			}
		})
	}
}

// Where no desktop picker can be shown, or the host wants none, the dialog itself is up on return,
// with no goroutine in between.
func TestShowNativeWithoutADesktopIsImmediate(t *testing.T) {
	for i, m := range append(nativeShows, nativeShows...) {
		d, dir := newTestFileDialog(t)
		d.NoNative = i >= len(nativeShows)
		stubNativePicker(t, d.NoNative, func(nativePick) ([]string, bool) {
			t.Error("started a desktop picker")
			return nil, false
		})
		var chosen []string
		if !m.show(d, nil, dir, &chosen, nil) || !d.Visible() || d.mode != m.mode || d.multi() != m.multi {
			t.Errorf("%s: visible=%v mode=%v multi=%v", m.name, d.Visible(), d.mode, d.multi())
		}
	}
}

func TestNativeStart(t *testing.T) {
	_, dir := newTestFileDialog(t)
	t.Chdir(dir)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode      FileDialogMode
		start     string
		dir, name string
	}{
		{FileDialogOpen, "", wd, ""},
		{FileDialogOpen, dir, dir, ""},
		{FileDialogOpen, filepath.Join(dir, "main.go"), dir, "main.go"},
		{FileDialogOpen, filepath.Join(dir, "gone.sql"), dir, ""},
		{FileDialogSave, "query.sql", wd, "query.sql"},
		{FileDialogSave, filepath.Join(dir, "src", "new.sql"), filepath.Join(dir, "src"), "new.sql"},
		{FileDialogSave, filepath.Join(dir, "gone", "new.sql"), wd, "new.sql"},
		{FileDialogFolder, filepath.Join(dir, "src"), filepath.Join(dir, "src"), ""},
		{FileDialogFolder, filepath.Join(dir, "main.go"), dir, ""},
	} {
		if d, n := nativeStart(nativePick{mode: tc.mode, startPath: tc.start}); d != tc.dir || n != tc.name {
			t.Errorf("%v %q: (%q, %q), want (%q, %q)", tc.mode, tc.start, d, n, tc.dir, tc.name)
		}
	}
}
