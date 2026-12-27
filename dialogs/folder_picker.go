package dialogs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/radix29/tuikit/loop"
)

// PickNativeFolder opens the desktop's own folder picker titled title,
// starting in dir, and blocks until it closes: call it off the UI goroutine
// (ShowNativeFolder does). path is cleaned, with no trailing separator. An
// empty path with available=true means the user cancelled; available=false
// means no desktop picker can be shown here (an SSH session, no display, the
// helper missing or failing), so a caller falls back to FileDialog.ShowFolder.
func PickNativeFolder(title, dir string) (path string, available bool) {
	if !nativeFolderUsable(runtime.GOOS, os.Getenv) {
		return "", false
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", windowsFolderPicker)
		cmd.Env = append(os.Environ(), "TUIKIT_PICKER_TITLE="+title, "TUIKIT_PICKER_START="+dir,
			"TUIKIT_PICKER_PARENT="+strconv.Itoa(os.Getpid()))
	case "darwin":
		cmd = exec.Command("osascript", "-e", `on run argv
try
  return POSIX path of (choose folder with prompt (item 1 of argv) default location (POSIX file (item 2 of argv)))
on error number -128
  return ""
end try
end run`, title, dir)
	default:
		cmd = exec.Command("zenity", "--file-selection", "--directory", "--title="+title, "--filename="+dir+"/")
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	code := 0
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		code = e.ExitCode()
	} else if err != nil {
		code = -1 // not started: no such helper
	}
	return nativeFolderResult(runtime.GOOS, code, string(out), stderr.String())
}

// nativeFolderUsable reports whether a desktop picker would show on a screen
// the user is looking at. Over SSH it would not: a Windows service session
// has no desktop, and on macOS or under a tmux server started from the
// desktop, a Linux DISPLAY of ":0" opens it on the machine's own monitor, where
// the blocked call waits for a click nobody can see. Only an X11-forwarded
// DISPLAY ("host:10.0") reaches the SSH user.
func nativeFolderUsable(goos string, getenv func(string) string) bool {
	ssh := getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != ""
	switch goos {
	case "windows":
		return !ssh && getenv("SESSIONNAME") != "Services"
	case "darwin":
		return !ssh
	}
	display := getenv("DISPLAY")
	if ssh {
		return display != "" && !strings.HasPrefix(display, ":")
	}
	return display != "" || getenv("WAYLAND_DISPLAY") != ""
}

// nativeFolderResult reads a picker helper's exit: code is its exit code, -1
// when it could not be started.
//
// Exit 1 is a cancel from the Windows script and from zenity, but zenity
// also exits 1 when it cannot open its display (a stale DISPLAY in a container
// or a dead X forward), which must fall back rather than do nothing. osascript
// returns "" for a cancel and exits non-zero only on an error.
func nativeFolderResult(goos string, code int, stdout, stderr string) (string, bool) {
	if code == 1 && goos != "darwin" {
		failed := strings.Contains(strings.ToLower(stderr), "display")
		return "", !failed
	}
	if code != 0 {
		return "", false
	}
	path := strings.TrimRight(stdout, "\r\n")
	if path == "" {
		return "", true
	}
	return filepath.Clean(path), true
}

// ShowNativeFolder lets the user choose a local folder: the desktop's picker
// when PickNativeFolder can show one, run on r's goroutine since it blocks,
// otherwise this dialog's ShowFolder. Call it from the UI goroutine; r.Post
// must deliver to it. onChoose runs there with the folder chosen, never on a
// cancel.
//
// A desktop picker is not modal to the terminal, so the host's own dialog keeps
// its keys while one is up. A second call before it closes does nothing and
// returns false, so a repeated Browse cannot stack pickers. wanted, if not nil,
// is asked on the UI goroutine before the result is used: a host whose dialog
// closed meanwhile returns false, and neither onChoose nor the fallback runs.
func (d *FileDialog) ShowNativeFolder(r *loop.Runner, title, dir string, onChoose func(path string), wanted func() bool) bool {
	return r.GoOnce(&d.nativePending, "choosing a folder", func() func() {
		path, available := pickNativeFolder(title, dir)
		return func() {
			switch {
			case wanted != nil && !wanted():
			case !available:
				d.ShowFolder(title, dir, onChoose)
			case path != "":
				onChoose(path)
			}
		}
	})
}

// pickNativeFolder is PickNativeFolder, replaced by tests: they must never
// open a desktop window.
var pickNativeFolder = PickNativeFolder

// windowsFolderPicker shows the Vista-style IFileOpenDialog in folder mode:
// WinForms' FolderBrowserDialog under Windows PowerShell is the legacy
// SHBrowseForFolder tree, which ignores the start folder and opens taller than
// a laptop screen with its buttons off the bottom. The dialog is owned by the
// foreground window (the terminal that asked) so it opens on top of it.
// Exit 1 = cancelled, 2 = failed (the caller falls back to the TUI picker).
// The path goes out as raw UTF-8 bytes: setting [Console]::OutputEncoding
// would switch the console the child shares with the host to code page 65001,
// and leave it there after the host exits.
const windowsFolderPicker = `
$ErrorActionPreference = 'Stop'
try {
  Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class TuikitFolderPicker {
  [ComImport, Guid("DC1C5A9C-E88A-4dde-A5A1-60F82A20AEF7")] class FileOpenDialog {}
  [ComImport, Guid("42f85136-db7e-439c-85f1-e4075d135fc8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileDialog {
    [PreserveSig] int Show(IntPtr parent);
    void SetFileTypes(uint c, IntPtr f);
    void SetFileTypeIndex(uint i);
    void GetFileTypeIndex(out uint i);
    void Advise(IntPtr e, out uint c);
    void Unadvise(uint c);
    void SetOptions(uint o);
    void GetOptions(out uint o);
    void SetDefaultFolder(IShellItem i);
    void SetFolder(IShellItem i);
    void GetFolder(out IShellItem i);
    void GetCurrentSelection(out IShellItem i);
    void SetFileName([MarshalAs(UnmanagedType.LPWStr)] string n);
    void GetFileName([MarshalAs(UnmanagedType.LPWStr)] out string n);
    void SetTitle([MarshalAs(UnmanagedType.LPWStr)] string t);
    void SetOkButtonLabel([MarshalAs(UnmanagedType.LPWStr)] string l);
    void SetFileNameLabel([MarshalAs(UnmanagedType.LPWStr)] string l);
    void GetResult(out IShellItem i);
  }
  [ComImport, Guid("43826D1E-E718-42EE-BC55-A1E261C37BFE"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IShellItem {
    void BindToHandler(IntPtr pbc, ref Guid bhid, ref Guid riid, out IntPtr ppv);
    void GetParent(out IShellItem i);
    void GetDisplayName(uint sigdn, [MarshalAs(UnmanagedType.LPWStr)] out string name);
  }
  [DllImport("shell32.dll", CharSet = CharSet.Unicode, PreserveSig = false)]
  static extern void SHCreateItemFromParsingName(string path, IntPtr pbc, [MarshalAs(UnmanagedType.LPStruct)] Guid riid, out IShellItem item);
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  public static string Pick(string title, string start, int parent) {
    // A picker outliving its host would sit on screen with nobody to read it.
    try {
      var host = System.Diagnostics.Process.GetProcessById(parent);
      var watch = new System.Threading.Thread(() => { host.WaitForExit(); Environment.Exit(1); });
      watch.IsBackground = true;
      watch.Start();
    } catch (Exception) { }
    IFileDialog d = (IFileDialog)new FileOpenDialog();
    d.SetOptions(0x20 | 0x40 | 0x8); // FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM | FOS_NOCHANGEDIR
    d.SetTitle(title);
    try {
      IShellItem folder;
      SHCreateItemFromParsingName(start, IntPtr.Zero, typeof(IShellItem).GUID, out folder);
      d.SetFolder(folder);
    } catch (Exception) { }
    int hr = d.Show(GetForegroundWindow());
    if (hr == unchecked((int)0x800704C7)) return null; // ERROR_CANCELLED
    Marshal.ThrowExceptionForHR(hr);
    IShellItem result;
    d.GetResult(out result);
    string path;
    result.GetDisplayName(0x80058000, out path); // SIGDN_FILESYSPATH
    return path;
  }
}
"@
  $path = [TuikitFolderPicker]::Pick($env:TUIKIT_PICKER_TITLE, $env:TUIKIT_PICKER_START, [int]$env:TUIKIT_PICKER_PARENT)
  if ($path -eq $null) { exit 1 }
  $bytes = [Text.Encoding]::UTF8.GetBytes($path)
  $out = [Console]::OpenStandardOutput()
  $out.Write($bytes, 0, $bytes.Length)
  $out.Flush()
} catch { exit 2 }
`
