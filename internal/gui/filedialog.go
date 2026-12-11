package gui

import (
	"errors"
	"strings"

	tk "modernc.org/tk9.0"
)

// File dialogs. On Linux Tk draws its own dated dialog, so dcide asks the
// desktop for its file chooser (the XDG portal: GNOME's or KDE's, with a
// list you can sort, previews and recent files), else zenity, and only
// then falls back to Tk. Elsewhere Tk's dialogs are the system's own.
//
// The functions are called on the GUI thread and call done there, only
// when something was chosen. The desktop's dialog runs beside Tk's loop,
// so the window keeps drawing while it is open.

// filter is a named set of file extensions (".png"); no extensions is
// every file.
type filter struct {
	name string
	exts []string
}

var (
	picturesExts = []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp"}
	videoExts    = []string{".mp4", ".mov", ".m4v", ".3gp", ".mkv", ".webm"}
	soundExts    = []string{".wav", ".aiff", ".aif", ".flac", ".mp3", ".ogg", ".opus", ".aac", ".m4a", ".mka"}
	textExts     = []string{".txt", ".json", ".jsonl", ".md", ".log", ".csv", ".tsv"}

	allFiles     = filter{"All files", nil}
	inputFilters = []filter{
		{"Everything dcide reads", concat(textExts, picturesExts, videoExts, soundExts)},
		{"Pictures", picturesExts}, {"Video", videoExts}, {"Sound", soundExts}, {"Text and JSON", textExts}, allFiles,
	}
	mediaFilters = []filter{{"Sound and video", concat(soundExts, videoExts)}, allFiles}
	jsonFilters  = []filter{{"JSON", []string{".json"}}, allFiles}
)

func concat(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

// errNoNative says the desktop has no dialog dcide can use.
var errNoNative = errors.New("no desktop file dialog")

// dialogOpen keeps to one dialog at a time.
var dialogOpen bool

// dialogWarn reports a desktop dialog that failed, before Tk's is used.
var dialogWarn = func(error) {}

// request is what a dialog asks for.
type request struct {
	title    string
	multiple bool
	folder   bool
	save     bool
	name     string // save: the suggested name
	filters  []filter
}

func openFiles(title string, multiple bool, filters []filter, done func([]string)) {
	ask(request{title: title, multiple: multiple, filters: filters}, done)
}

func chooseFolder(title string, done func(string)) {
	ask(request{title: title, folder: true}, func(p []string) { done(p[0]) })
}

func saveFile(title, name string, done func(string)) {
	ask(request{title: title, save: true, name: name}, func(p []string) { done(p[0]) })
}

func ask(r request, done func([]string)) {
	if dialogOpen {
		return
	}
	dialogOpen = true
	parent := strings.TrimPrefix(tcl("wm frame ."), "0x")
	go func() {
		paths, err := nativeDialog(parent, r)
		post(func() {
			dialogOpen = false
			if err != nil {
				if !errors.Is(err, errNoNative) {
					dialogWarn(err)
				}
				paths = tkDialog(r)
			}
			if len(paths) > 0 && paths[0] != "" {
				done(paths)
			}
		})
	}()
}

// tkDialog is Tk's own dialog.
func tkDialog(r request) []string {
	defer func() { tk.Error = nil }()
	switch {
	case r.folder:
		return []string{tk.ChooseDirectory(tk.Title(r.title))}
	case r.save:
		return []string{tk.GetSaveFile(tk.Title(r.title), tk.Initialfile(r.name))}
	}
	opts := []tk.Opt{tk.Title(r.title), tk.Multiple(r.multiple)}
	if len(r.filters) > 0 {
		var fts []tk.FileType
		for _, f := range r.filters {
			exts := f.exts
			if exts == nil {
				exts = []string{"*"}
			}
			fts = append(fts, tk.FileType{TypeName: f.name, Extensions: exts})
		}
		opts = append(opts, tk.Filetypes(fts))
	}
	return tk.GetOpenFile(opts...)
}

// globs are a filter's extensions as patterns, in both cases: GTK's
// match case.
func (f filter) globs() []string {
	if f.exts == nil {
		return []string{"*"}
	}
	var out []string
	for _, e := range f.exts {
		out = append(out, "*"+strings.ToLower(e), "*"+strings.ToUpper(e))
	}
	return out
}
