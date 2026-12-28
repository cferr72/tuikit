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

// nativePick is what a desktop picker is asked for. startPath is as
// FileDialog's own Show* methods take it.
type nativePick struct {
	mode             FileDialogMode
	multi            bool // FileDialogOpen only
	title, startPath string
}

// PickNativeFolder opens the desktop's own folder picker titled title,
// starting in dir, and blocks until it closes: call it off the UI goroutine
// (ShowNativeFolder does). path is cleaned, with no trailing separator. An
// empty path with available=true means the user cancelled; available=false
// means no desktop picker can be shown here (an SSH session, no display, the
// helper missing or failing), so a caller falls back to FileDialog.ShowFolder.
func PickNativeFolder(title, dir string) (path string, available bool) {
	if !nativePickerUsable(runtime.GOOS, os.Getenv) {
		return "", false
	}
	paths, available := runNativePicker(nativePick{mode: FileDialogFolder, title: title, startPath: dir})
	if len(paths) == 0 {
		return "", available
	}
	return paths[0], available
}

// runNativePicker runs the platform's picker for p and blocks until it closes.
// No paths with available=true is a cancel; available=false, a helper missing
// or failing. In Save mode the picker itself has asked about an overwrite.
func runNativePicker(p nativePick) (paths []string, available bool) {
	dir, name := nativeStart(p)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", windowsPicker)
		cmd.Env = append(os.Environ(), "TUIKIT_PICKER_TITLE="+p.title, "TUIKIT_PICKER_START="+dir,
			"TUIKIT_PICKER_NAME="+name, "TUIKIT_PICKER_MODE="+windowsPickerMode(p),
			"TUIKIT_PICKER_PARENT="+strconv.Itoa(os.Getpid()))
	case "darwin":
		cmd = exec.Command("osascript", "-e", darwinPicker(p), p.title, dir, name)
	default:
		cmd = exec.Command("zenity", zenityArgs(p, dir, name)...)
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
	return nativePickerResult(runtime.GOOS, code, string(out), stderr.String())
}

// nativeStart splits p.startPath into an existing absolute directory and the
// file name to offer. A directory that is gone becomes the working directory:
// osascript fails on one, and there is no listing here to show the error in.
// An Open offers only a name that exists, a Folder none.
func nativeStart(p nativePick) (dir, name string) {
	var fs LocalFileSystem
	dir, name = new(FileDialog).splitStartPath(p.startPath)
	if abs, err := filepath.Abs(fs.Clean(dir)); err == nil {
		dir = abs
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		dir = fs.Default()
	}
	if p.mode == FileDialogFolder {
		return dir, ""
	}
	if p.mode == FileDialogOpen && name != "" {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			name = ""
		}
	}
	return dir, name
}

// zenityArgs is zenity's command line for p. zenity 4 always asks about an
// overwrite and ignores --confirm-overwrite; zenity 3 asks only when given it.
func zenityArgs(p nativePick, dir, name string) []string {
	args := []string{"--file-selection", "--title=" + p.title,
		"--filename=" + strings.TrimSuffix(dir, "/") + "/" + name}
	switch {
	case p.mode == FileDialogFolder:
		args = append(args, "--directory")
	case p.mode == FileDialogSave:
		args = append(args, "--save", "--confirm-overwrite")
	case p.multi:
		args = append(args, "--multiple", "--separator=\n")
	}
	return args
}

// darwinPicker is the AppleScript for p, run with the title, directory and
// file name as its arguments. It returns one path a line, "" for a cancel.
func darwinPicker(p nativePick) string {
	choose := "choose file"
	switch {
	case p.mode == FileDialogFolder:
		choose = "choose folder"
	case p.mode == FileDialogSave:
		choose = "choose file name default name (item 3 of argv)"
	case p.multi:
		choose = "choose file multiple selections allowed true"
	}
	return `on run argv
try
  set chosen to (` + choose + ` with prompt (item 1 of argv) default location (POSIX file (item 2 of argv)))
  if class of chosen is not list then set chosen to {chosen}
  set out to ""
  repeat with f in chosen
    set out to out & POSIX path of (contents of f) & linefeed
  end repeat
  return out
on error number -128
  return ""
end try
end run`
}

// windowsPickerMode names p's mode for windowsPicker.
func windowsPickerMode(p nativePick) string {
	switch {
	case p.mode == FileDialogFolder:
		return "folder"
	case p.mode == FileDialogSave:
		return "save"
	case p.multi:
		return "multi"
	}
	return "open"
}

// nativePickerUsable reports whether a desktop picker would show on a screen
// the user is looking at. Over SSH it would not: a Windows service session
// has no desktop, and on macOS or under a tmux server started from the
// desktop, a Linux DISPLAY of ":0" opens it on the machine's own monitor, where
// the blocked call waits for a click nobody can see. Only an X11-forwarded
// DISPLAY ("host:10.0") reaches the SSH user.
func nativePickerUsable(goos string, getenv func(string) string) bool {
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

// nativePickerResult reads a picker helper's exit: code is its exit code, -1
// when it could not be started.
//
// Exit 1 is a cancel from the Windows script and from zenity, but zenity
// also exits 1 when it cannot open its display (a stale DISPLAY in a container
// or a dead X forward), which must fall back rather than do nothing. osascript
// returns "" for a cancel and exits non-zero only on an error.
func nativePickerResult(goos string, code int, stdout, stderr string) ([]string, bool) {
	if code == 1 && goos != "darwin" {
		failed := strings.Contains(strings.ToLower(stderr), "display")
		return nil, !failed
	}
	if code != 0 {
		return nil, false
	}
	var paths []string
	for line := range strings.Lines(stdout) {
		if path := strings.TrimRight(line, "\r\n"); path != "" {
			paths = append(paths, filepath.Clean(path))
		}
	}
	return paths, true
}

// ShowNativeFolder lets the user choose a local folder: the desktop's picker
// where one can be shown, run on r's goroutine since it blocks, otherwise this
// dialog's ShowFolder. Call it from the UI goroutine; r.Post must deliver to
// it. onChoose runs there with the folder chosen, never on a cancel.
//
// A desktop picker is not modal to the terminal, so the host keeps its keys
// while one is up, and onChoose must allow for what changed meanwhile. A
// second native picker of any kind before it closes does nothing and returns
// false, so a repeated Browse cannot stack them. wanted, if not nil, is asked
// on the UI goroutine before the result is used: a host whose dialog closed
// meanwhile returns false, and neither onChoose nor the fallback runs.
func (d *FileDialog) ShowNativeFolder(r *loop.Runner, title, dir string, onChoose func(path string), wanted func() bool) bool {
	return d.showNative(r, nativePick{mode: FileDialogFolder, title: title, startPath: dir}, wanted, single(onChoose),
		func() { d.ShowFolder(title, dir, onChoose) })
}

// ShowNativeOpen is ShowOpen through the desktop's picker, on
// ShowNativeFolder's terms.
func (d *FileDialog) ShowNativeOpen(r *loop.Runner, title, startPath string, onChoose func(path string), wanted func() bool) bool {
	return d.showNative(r, nativePick{mode: FileDialogOpen, title: title, startPath: startPath}, wanted, single(onChoose),
		func() { d.ShowOpen(title, startPath, onChoose) })
}

// ShowNativeOpenMulti is ShowOpenMulti through the desktop's picker, on
// ShowNativeFolder's terms.
func (d *FileDialog) ShowNativeOpenMulti(r *loop.Runner, title, startPath string, onChoose func(paths []string), wanted func() bool) bool {
	return d.showNative(r, nativePick{mode: FileDialogOpen, multi: true, title: title, startPath: startPath}, wanted, onChoose,
		func() { d.ShowOpenMulti(title, startPath, onChoose) })
}

// ShowNativeSave is ShowSave through the desktop's picker, on
// ShowNativeFolder's terms. The desktop's picker asks about an overwrite
// itself, so OnConfirmOverwrite runs only for the fallback.
func (d *FileDialog) ShowNativeSave(r *loop.Runner, title, startPath string, onChoose func(path string), wanted func() bool) bool {
	return d.showNative(r, nativePick{mode: FileDialogSave, title: title, startPath: startPath}, wanted, single(onChoose),
		func() { d.ShowSave(title, startPath, onChoose) })
}

func single(onChoose func(string)) func([]string) {
	return func(paths []string) { onChoose(paths[0]) }
}

// showNative runs p's picker and hands its paths to choose, or runs fallback:
// at once where NoNative is set or no picker can be shown, so the dialog is up when the call
// returns, and later when the helper turns out not to work.
func (d *FileDialog) showNative(r *loop.Runner, p nativePick, wanted func() bool, choose func([]string), fallback func()) bool {
	if d.nativePending {
		return false
	}
	if d.NoNative || !nativePickerReady() {
		fallback()
		return true
	}
	return r.GoOnce(&d.nativePending, "choosing a file", func() func() {
		paths, available := pickNative(p)
		return func() {
			switch {
			case wanted != nil && !wanted():
			case !available:
				fallback()
			case len(paths) > 0:
				choose(paths)
			}
		}
	})
}

// nativePickerReady reports whether a desktop picker is worth starting. It and
// pickNative are replaced by tests, which must never open a desktop window.
var nativePickerReady = func() bool {
	if !nativePickerUsable(runtime.GOOS, os.Getenv) {
		return false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return true // the helper ships with the system
	}
	_, err := exec.LookPath("zenity")
	return err == nil
}

var pickNative = runNativePicker

// windowsPicker shows the Vista-style IFileOpenDialog or IFileSaveDialog. For a
// folder, WinForms' FolderBrowserDialog under Windows PowerShell is the legacy
// SHBrowseForFolder tree, which ignores the start folder and opens taller than
// a laptop screen with its buttons off the bottom. The dialog is owned by the
// foreground window (the terminal that asked) so it opens on top of it.
// Exit 1 = cancelled, 2 = failed (the caller falls back to the TUI picker).
// The path goes out as raw UTF-8 bytes: setting [Console]::OutputEncoding
// would switch the console the child shares with the host to code page 65001,
// and leave it there after the host exits.
const windowsPicker = `
$ErrorActionPreference = 'Stop'
try {
  Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class TuikitPicker {
  [ComImport, Guid("DC1C5A9C-E88A-4dde-A5A1-60F82A20AEF7")] class FileOpenDialog {}
  [ComImport, Guid("C0B4E2F3-BA21-4773-8DBA-335EC946EB8B")] class FileSaveDialog {}
  [ComImport, Guid("42f85136-db7e-439c-85f1-e4075d135fc8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileDialog {
    [PreserveSig] int Show(IntPtr parent);
    void SetFileTypes(uint c, [MarshalAs(UnmanagedType.LPArray)] FilterSpec[] f);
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
    void AddPlace(IShellItem i, int where);
    void SetDefaultExtension([MarshalAs(UnmanagedType.LPWStr)] string e);
  }
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
  struct FilterSpec {
    [MarshalAs(UnmanagedType.LPWStr)] public string Name;
    [MarshalAs(UnmanagedType.LPWStr)] public string Spec;
  }
  // C# COM interfaces do not inherit their base's slots: all are repeated.
  [ComImport, Guid("d57c7288-d4ad-4768-be02-9d969532d960"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileOpenDialog {
    [PreserveSig] int Show(IntPtr parent);
    void SetFileTypes(uint c, [MarshalAs(UnmanagedType.LPArray)] FilterSpec[] f);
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
    void AddPlace(IShellItem i, int where);
    void SetDefaultExtension([MarshalAs(UnmanagedType.LPWStr)] string e);
    void Close(int hr);
    void SetClientGuid(ref Guid g);
    void ClearClientData();
    void SetFilter(IntPtr f);
    void GetResults(out IShellItemArray a);
    void GetSelectedItems(out IShellItemArray a);
  }
  [ComImport, Guid("b63ea76d-1f85-456f-a19c-48159efa858b"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IShellItemArray {
    void BindToHandler(IntPtr pbc, ref Guid bhid, ref Guid riid, out IntPtr ppv);
    void GetPropertyStore(int flags, ref Guid riid, out IntPtr ppv);
    void GetPropertyDescriptionList(IntPtr key, ref Guid riid, out IntPtr ppv);
    void GetAttributes(int flags, uint mask, out uint attribs);
    void GetCount(out uint n);
    void GetItemAt(uint i, out IShellItem item);
    void EnumItems(out IntPtr e);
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
  static string PathOf(IShellItem item) {
    string path;
    item.GetDisplayName(0x80058000, out path); // SIGDN_FILESYSPATH
    return path;
  }
  // One path a line, or null for a cancel.
  public static string Pick(string mode, string title, string start, string name, int parent) {
    // A picker outliving its host would sit on screen with nobody to read it.
    try {
      var host = System.Diagnostics.Process.GetProcessById(parent);
      var watch = new System.Threading.Thread(() => { host.WaitForExit(); Environment.Exit(1); });
      watch.IsBackground = true;
      watch.Start();
    } catch (Exception) { }
    IFileDialog d = mode == "save" ? (IFileDialog)new FileSaveDialog() : (IFileDialog)new FileOpenDialog();
    uint options = 0x40 | 0x8 | 0x800; // FOS_FORCEFILESYSTEM | FOS_NOCHANGEDIR | FOS_PATHMUSTEXIST
    if (mode == "folder") options |= 0x20;            // FOS_PICKFOLDERS
    else if (mode == "save") options |= 0x2;          // FOS_OVERWRITEPROMPT
    else options |= 0x1000;                           // FOS_FILEMUSTEXIST
    if (mode == "multi") options |= 0x200;            // FOS_ALLOWMULTISELECT
    d.SetOptions(options);
    // Explorer hides known extensions, so "a.sql" is offered as "a" and a name
    // typed over it has none: the offered one is the default.
    string ext = System.IO.Path.GetExtension(name ?? "");
    if (mode == "save" && ext.Length > 1) {
      var types = new FilterSpec[2];
      types[0].Name = ext.Substring(1).ToUpperInvariant() + " files (*" + ext + ")"; types[0].Spec = "*" + ext;
      types[1].Name = "All files (*.*)"; types[1].Spec = "*.*";
      d.SetFileTypes(2, types);
      d.SetDefaultExtension(ext.Substring(1));
    }
    if (!String.IsNullOrEmpty(name)) d.SetFileName(name);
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
    if (mode != "multi") {
      d.GetResult(out result);
      return PathOf(result);
    }
    IShellItemArray results;
    ((IFileOpenDialog)d).GetResults(out results);
    uint count;
    results.GetCount(out count);
    var paths = new string[count];
    for (uint i = 0; i < count; i++) {
      results.GetItemAt(i, out result);
      paths[i] = PathOf(result);
    }
    return String.Join("\n", paths);
  }
}
"@
  $path = [TuikitPicker]::Pick($env:TUIKIT_PICKER_MODE, $env:TUIKIT_PICKER_TITLE, $env:TUIKIT_PICKER_START, $env:TUIKIT_PICKER_NAME, [int]$env:TUIKIT_PICKER_PARENT)
  if ($path -eq $null) { exit 1 }
  $bytes = [Text.Encoding]::UTF8.GetBytes($path)
  $out = [Console]::OpenStandardOutput()
  $out.Write($bytes, 0, $bytes.Length)
  $out.Flush()
} catch { exit 2 }
`
