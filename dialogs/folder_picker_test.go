package dialogs

import (
	"path/filepath"
	"testing"

	"github.com/radix29/tuikit/loop"
)

func TestNativeFolderUsable(t *testing.T) {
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
		if got := nativeFolderUsable(tc.goos, func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%s %v: usable=%v, want %v", tc.goos, tc.env, got, tc.want)
		}
	}
}

func TestNativeFolderResult(t *testing.T) {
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
		{"darwin", 0, "\n", "", "", true},
		{"darwin", 1, "", "execution error", "", false},
		{"windows", 1, "", "", "", true},
		{"linux", 1, "", "Gtk-WARNING: theme parsing error", "", true},
		{"linux", 1, "", "Gtk-WARNING: cannot open display: :9", "", false},
		{"windows", 2, "", "", "", false},
		{"linux", -1, "", "", "", false},
	} {
		path, available := nativeFolderResult(tc.goos, tc.code, tc.stdout, tc.stderr)
		if path != tc.path || available != tc.available {
			t.Errorf("%s exit %d %q: (%q, %v), want (%q, %v)", tc.goos, tc.code, tc.stderr, path, available, tc.path, tc.available)
		}
	}
}

// ShowNativeFolder runs one picker at a time and posts its outcome: a choice to
// onChoose, an unavailable picker to ShowFolder, nothing once unwanted.
func TestShowNativeFolder(t *testing.T) {
	d, dir := newTestFileDialog(t)
	release := make(chan struct{})
	result := struct {
		path      string
		available bool
	}{}
	pickNativeFolder = func(string, string) (string, bool) {
		<-release
		return result.path, result.available
	}
	t.Cleanup(func() { pickNativeFolder = PickNativeFolder })
	posted := make(chan func(), 1)
	r := &loop.Runner{Post: func(fn func()) { posted <- fn }}

	for _, tc := range []struct {
		path      string
		available bool
		wanted    bool
		chosen    string
		fallback  bool
	}{
		{dir, true, true, dir, false},
		{"", true, true, "", false},
		{"", false, true, "", true},
		{dir, true, false, "", false},
	} {
		d.Hide()
		var chosen string
		result.path, result.available = tc.path, tc.available
		show := func() bool {
			return d.ShowNativeFolder(r, "Folder", dir, func(p string) { chosen = p }, func() bool { return tc.wanted })
		}
		if !show() || show() {
			t.Fatal("want the first call to start a picker and a second, while it is up, to do nothing")
		}
		release <- struct{}{}
		(<-posted)()
		if chosen != tc.chosen || d.Visible() != tc.fallback || d.nativePending {
			t.Errorf("%+v: chosen=%q, fallback shown=%v, pending=%v", tc, chosen, d.Visible(), d.nativePending)
		}
	}
}
