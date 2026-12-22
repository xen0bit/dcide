package webui

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/input/docs"
)

// The files the page asks about are uploaded once, as they are added, and
// named by an id in later requests: a video can be hundreds of megabytes,
// and it is asked about, shown frame by frame and transcribed. They are
// kept in a private temporary folder, with their own names so their kind
// reads as it would from disk, and removed when the server stops or when
// the files kept outgrow MaxMedia.

// media is one uploaded file.
type media struct {
	ID   string     `json:"id"`
	Name string     `json:"name"`
	Size int64      `json:"size"`
	Kind input.Kind `json:"kind,omitempty"`
	// Info says what it is in a few words: its size, a picture's pixels.
	Info string `json:"info,omitempty"`
	// Error says why it cannot be read, when it cannot.
	Error string `json:"error,omitempty"`

	path string
	used time.Time
}

type mediaStore struct {
	max      int64
	maxFiles int           // 0: any number
	ttl      time.Duration // 0: kept until evicted for room

	mu    sync.Mutex
	dir   string
	files map[string]*media
	total int64
}

func newMediaStore(max int64) *mediaStore {
	return &mediaStore{max: max, files: map[string]*media{}}
}

// folder is the store's folder, made on first use.
func (s *mediaStore) folder() (string, error) {
	if s.dir != "" {
		return s.dir, nil
	}
	dir, err := os.MkdirTemp("", "dcide-web-*")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	s.dir = dir
	return dir, nil
}

// safeName is a file name kept to what any file system takes, its
// extension kept: the kind of a document or sound reads from it.
func safeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == 0 || r < ' ' || strings.ContainsRune(`<>:"|?*`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ". ")
	if out == "" {
		out = "file"
	}
	if len(out) > 120 {
		ext := filepath.Ext(out)
		if len(ext) > 16 {
			ext = ""
		}
		out = out[:120-len(ext)] + ext
	}
	return out
}

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// add keeps what r holds as a file called name.
func (s *mediaStore) add(name string, r io.Reader, limit int64) (*media, error) {
	s.mu.Lock()
	dir, err := s.folder()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	id := newID()
	sub := filepath.Join(dir, id)
	if err := os.Mkdir(sub, 0o700); err != nil {
		return nil, err
	}
	m := &media{ID: id, Name: filepath.Base(name), path: filepath.Join(sub, safeName(name)), used: time.Now()}
	if m.Name == "" || m.Name == "." || m.Name == "/" {
		m.Name = "file"
	}
	f, err := os.OpenFile(m.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.RemoveAll(sub)
		return nil, err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = errTooLarge
	}
	if err != nil {
		_ = os.RemoveAll(sub)
		return nil, err
	}
	m.Size = n
	sniffMedia(m)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[id] = m
	s.total += n
	s.evict(id)
	return m, nil
}

var errTooLarge = errors.New("the file is larger than this server takes (--http-max-body)")

// evict removes the files unused for longer than ttl, then the least
// recently used until the rest fit, keeping keep.
func (s *mediaStore) evict(keep string) {
	if s.ttl > 0 {
		cut := time.Now().Add(-s.ttl)
		for id, m := range s.files {
			if id != keep && m.used.Before(cut) {
				s.removeLocked(id)
			}
		}
	}
	for s.total > s.max || s.maxFiles > 0 && len(s.files) > s.maxFiles {
		var oldest *media
		for _, m := range s.files {
			if m.ID != keep && (oldest == nil || m.used.Before(oldest.used)) {
				oldest = m
			}
		}
		if oldest == nil {
			return
		}
		s.removeLocked(oldest.ID)
	}
}

func (s *mediaStore) removeLocked(id string) {
	m, ok := s.files[id]
	if !ok {
		return
	}
	delete(s.files, id)
	s.total -= m.Size
	_ = os.RemoveAll(filepath.Dir(m.path))
}

// get is a file by id, marked as used.
func (s *mediaStore) get(id string) (*media, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.files[id]
	if ok && s.ttl > 0 && time.Since(m.used) > s.ttl {
		s.removeLocked(id)
		return nil, false
	}
	if ok {
		m.used = time.Now()
	}
	return m, ok
}

func (s *mediaStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(id)
}

func (s *mediaStore) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files, s.total = map[string]*media{}, 0
	if s.dir == "" {
		return nil
	}
	err := os.RemoveAll(s.dir)
	s.dir = ""
	return err
}

// sniffMedia says what a file is, as the window's inputs list does.
func sniffMedia(m *media) {
	m.Info = humanBytes(m.Size)
	if input.IsDocument(m.path) {
		m.Kind, m.Info = input.Text, "document, "+m.Info
		return
	}
	fh, err := os.Open(m.path)
	if err != nil {
		m.Error = err.Error()
		return
	}
	defer func() { _ = fh.Close() }()
	head := make([]byte, 64<<10)
	n, _ := io.ReadFull(fh, head)
	head = head[:n]
	k, err := input.Sniff(head)
	switch {
	case err == nil:
	case len(head) == 64<<10:
		k = input.Text // a long text file: not all of it was read
	default:
		m.Error = err.Error()
		return
	}
	m.Kind = k
	switch k {
	case input.Image:
		if _, err := fh.Seek(0, io.SeekStart); err == nil {
			if c, _, err := image.DecodeConfig(fh); err == nil {
				m.Info = fmt.Sprintf("%d×%d", c.Width, c.Height)
			}
		}
	case input.Video:
		switch strings.ToLower(filepath.Ext(m.Name)) {
		case ".m4a", ".mka", ".aac":
			m.Kind = input.Audio // a sound-only MP4 or Matroska: its tracks tell
		}
	}
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// upload is POST /ui/api/media?name=NAME: the body is the file.
func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		fail(w, http.StatusBadRequest, "name the file: ?name=")
		return
	}
	if tool := docs.Converter(name); tool != "" && !h.o.Converters {
		fail(w, http.StatusUnsupportedMediaType, "%s: this server does not run %s on uploaded files (its operator allows it with --http-allow-converters); send Word, Excel or PowerPoint's .docx, .xlsx or .pptx, or the text itself", name, tool)
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.o.MaxBody+1)
	m, err := h.media.add(name, body, h.o.MaxBody)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.Is(err, errTooLarge) || errors.As(err, &mbe) {
			fail(w, http.StatusRequestEntityTooLarge, "%s: %v", name, errTooLarge)
			return
		}
		fail(w, http.StatusInternalServerError, "keeping %s: %v", name, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *Handler) mediaInfo(w http.ResponseWriter, r *http.Request) {
	m, ok := h.media.get(r.PathValue("id"))
	if !ok {
		fail(w, http.StatusNotFound, "no file %q: upload it again", r.PathValue("id"))
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// maxShown is how much of a document's text the page is shown.
const maxShown = 256 << 10

// mediaText is GET /ui/api/media/{id}/text: the text a document is asked
// about as, to show beside it.
func (h *Handler) mediaText(w http.ResponseWriter, r *http.Request) {
	m, ok := h.media.get(r.PathValue("id"))
	if !ok {
		failInputs(w, errNoMedia{r.PathValue("id")})
		return
	}
	if !input.IsDocument(m.path) {
		fail(w, http.StatusBadRequest, "%s is not a document", m.Name)
		return
	}
	text, err := input.DocumentText(r.Context(), m.path)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: fmt.Sprintf("%s: %s", m.Name, strings.ReplaceAll(err.Error(), m.path, m.Name)), Input: true})
		return
	}
	cut := len(text) > maxShown
	if cut {
		text = strings.ToValidUTF8(text[:maxShown], "")
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "cut": cut})
}

func (h *Handler) forget(w http.ResponseWriter, r *http.Request) {
	h.media.remove(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

// errNoMedia is an input naming a file the server no longer has: the page
// uploads it again and retries.
type errNoMedia struct{ id string }

func (e errNoMedia) Error() string {
	return fmt.Sprintf("no file %q here: it was removed, or the server restarted; upload it again", e.id)
}

// Input is one input as the page sends it: text typed in, or an uploaded
// file by id.
type Input struct {
	Name  string `json:"name,omitempty"`
	Text  string `json:"text,omitempty"`
	Media string `json:"media,omitempty"`
	// Kind is what it is read as: auto (default), text, json, image,
	// video or audio.
	Kind string `json:"kind,omitempty"`
	// Item marks the file a flow run over each file is about.
	Item bool `json:"item,omitempty"`
}

// source is the input as a job reads it.
func (h *Handler) source(in Input, i int) (input.Source, error) {
	k, err := input.ParseKind(in.Kind)
	if err != nil {
		return input.Source{}, fmt.Errorf("input %d: %w", i+1, err)
	}
	if in.Media == "" {
		name := in.Name
		if name == "" {
			name = "text"
		}
		return input.Source{Name: name, Data: []byte(in.Text), Kind: k}, nil
	}
	m, ok := h.media.get(in.Media)
	if !ok {
		return input.Source{}, errNoMedia{in.Media}
	}
	name := in.Name
	if name == "" {
		name = m.Name
	}
	return input.Source{Name: name, Path: m.path, Kind: k}, nil
}

func (h *Handler) sources(ins []Input) ([]input.Source, error) {
	out := make([]input.Source, 0, len(ins))
	for i, in := range ins {
		src, err := h.source(in, i)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, nil
}

// failInputs writes an input's error: 410 for a file to upload again.
func failInputs(w http.ResponseWriter, err error) {
	var nm errNoMedia
	if errors.As(err, &nm) {
		writeJSON(w, http.StatusGone, map[string]any{"error": err.Error(), "media": nm.id})
		return
	}
	fail(w, http.StatusBadRequest, "%v", err)
}
