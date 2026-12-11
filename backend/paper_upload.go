package main

// Documents waiting in the print dialog. A file is uploaded once; while the
// dialog is open every change of setting asks for a new preview of the same
// upload, and Print sends it, without the file going up again. Uploads are
// kept in memory for a while after their last use, a few per person.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	paperUploadTTL     = 30 * time.Minute
	paperUploadsPerOne = 2
	paperUploadsBytes  = 300 << 20
	// Preview pictures kept per upload; each is a few tens of KB
	paperRenderCache = 240
)

// paperUpload is one document in the dialog. PDF is the document as a PDF
// (photos are converted on upload) and lives in its own temporary directory,
// where Ghostscript may read it.
type paperUpload struct {
	ID     string
	UserID uint
	Name   string
	Photo  bool
	Pages  []pageBox
	Path   string
	Size   int

	mu      sync.Mutex
	used    time.Time
	renders map[string]string // settings + side + size -> data URL
}

func (u *paperUpload) render(key string) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	v, ok := u.renders[key]
	return v, ok
}

func (u *paperUpload) keep(key, image string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.renders) >= paperRenderCache {
		u.renders = map[string]string{}
	}
	u.renders[key] = image
}

func (u *paperUpload) remove() { os.RemoveAll(filepath.Dir(u.Path)) }

// paperUploads holds the uploads.
type paperUploads struct {
	mu   sync.Mutex
	byID map[string]*paperUpload
}

var paperStore = &paperUploads{byID: map[string]*paperUpload{}}

// add reads a document into the store: a PDF as it is, a photo converted.
func (s *paperUploads) add(ctx context.Context, userID uint, name string, data []byte) (*paperUpload, error) {
	format, ok := sniffDocument(data)
	if !ok {
		return nil, fmt.Errorf("only PDF, PNG and JPEG files can be printed - save other documents as PDF first")
	}
	photo := format != "application/pdf"
	if photo {
		var err error
		if data, err = photoToPDF(data, format); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp("", "paper-upload-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "document.pdf")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pages, err := pdfPageBoxes(ctx, path)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	idBytes := make([]byte, 16)
	rand.Read(idBytes)
	u := &paperUpload{ID: hex.EncodeToString(idBytes), UserID: userID, Name: cleanJobName(name), Photo: photo,
		Pages: pages, Path: path, Size: len(data), used: time.Now(), renders: map[string]string{}}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	// A person's oldest uploads go first, then anyone's, to stay in bounds
	for {
		var mine, all []*paperUpload
		total := u.Size
		for _, o := range s.byID {
			all = append(all, o)
			total += o.Size
			if o.UserID == userID {
				mine = append(mine, o)
			}
		}
		var drop *paperUpload
		switch {
		case len(mine) >= paperUploadsPerOne:
			drop = oldest(mine)
		case total > paperUploadsBytes && len(all) > 0:
			drop = oldest(all)
		}
		if drop == nil {
			break
		}
		drop.remove()
		delete(s.byID, drop.ID)
	}
	s.byID[u.ID] = u
	return u, nil
}

func oldest(list []*paperUpload) *paperUpload {
	var o *paperUpload
	for _, u := range list {
		if o == nil || u.lastUsed().Before(o.lastUsed()) {
			o = u
		}
	}
	return o
}

func (u *paperUpload) lastUsed() time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.used
}

// get returns a person's upload, or nil when it has gone.
func (s *paperUploads) get(id string, userID uint) *paperUpload {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	u := s.byID[id]
	if u == nil || u.UserID != userID {
		return nil
	}
	u.mu.Lock()
	u.used = time.Now()
	u.mu.Unlock()
	return u
}

// drop forgets an upload once it has been printed.
func (s *paperUploads) drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.byID[id]; u != nil {
		u.remove()
		delete(s.byID, id)
	}
}

// prune drops uploads unused for a while. Call with s.mu held.
func (s *paperUploads) prune() {
	for id, u := range s.byID {
		if time.Since(u.lastUsed()) > paperUploadTTL {
			u.remove()
			delete(s.byID, id)
		}
	}
}
