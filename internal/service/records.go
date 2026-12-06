package service

// Notes and documents. Each is its own versioned resource: commands bump the row,
// not the application. Events carry ref app:<id>.

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"loker/internal/store"
)

// liveApp refuses a missing or deleted application. Archived ones still take notes.
func (u *unit) liveApp(id string) error {
	a, err := load(u, u.q.GetApplication, "app", id)
	if err == nil && a.DeletedAt.Valid {
		err = refused(ErrNotFound, "app:%s not found", id)
	}
	return err
}

func (u *unit) record(kind, appID, key, id string) error {
	u.change.Applications = true
	return u.event(kind, "app:"+appID, payload{key: id})
}

// AddNote adds a note written by actor.
func (s *Service) AddNote(ctx context.Context, actor, appID, body string) (store.Note, error) {
	var out store.Note
	if body = strings.TrimSpace(body); body == "" {
		return out, invalid("a note needs a body")
	}
	err := s.run(ctx, actor, func(u *unit) error {
		if err := u.liveApp(appID); err != nil {
			return err
		}
		var err error
		if out, err = u.q.CreateNote(u.ctx, store.CreateNoteParams{ID: store.NewID(), ApplicationID: appID, Author: text(actor), Body: body}); err != nil {
			return err
		}
		return u.record("note.added", appID, "note_id", out.ID)
	})
	return out, err
}

func (s *Service) editNote(ctx context.Context, actor, id string, version int64, restoring bool, kind string,
	edit func(*unit, *store.Note)) (store.Note, error) {
	var out store.Note
	err := s.run(ctx, actor, func(u *unit) error {
		n, err := load(u, u.q.GetNote, "note", id)
		if err != nil {
			return err
		}
		if err := check("note:"+id, n.DeletedAt, restoring, n.Version, version); err != nil {
			return err
		}
		if err := u.liveApp(n.ApplicationID); err != nil {
			return err
		}
		edit(u, &n)
		if out, err = u.q.SaveNote(u.ctx, store.SaveNoteParams{ID: n.ID, Body: n.Body, DeletedAt: n.DeletedAt}); err != nil {
			return err
		}
		return u.record(kind, n.ApplicationID, "note_id", n.ID)
	})
	return out, err
}

// UpdateNote replaces the body.
func (s *Service) UpdateNote(ctx context.Context, actor, id string, version int64, body string) (store.Note, error) {
	if body = strings.TrimSpace(body); body == "" {
		return store.Note{}, invalid("a note needs a body")
	}
	return s.editNote(ctx, actor, id, version, false, "note.updated", func(_ *unit, n *store.Note) { n.Body = body })
}

// DeleteNote soft-deletes a note.
func (s *Service) DeleteNote(ctx context.Context, actor, id string, version int64) (store.Note, error) {
	return s.editNote(ctx, actor, id, version, false, "note.deleted", func(u *unit, n *store.Note) { n.DeletedAt = text(u.now) })
}

// RestoreNote undoes DeleteNote.
func (s *Service) RestoreNote(ctx context.Context, actor, id string, version int64) (store.Note, error) {
	return s.editNote(ctx, actor, id, version, true, "note.restored", func(_ *unit, n *store.Note) { n.DeletedAt = sql.NullString{} })
}

// DocumentInput is the editable content of a document.
type DocumentInput struct {
	Kind       string // cv or cover_letter
	SourcePath string // file under ~/resume; only recorded, never opened
	ResumeID   string
	Status     string // draf (default) or terbit
}

func (in *DocumentInput) validate() error {
	if in.Status == "" {
		in.Status = "draf"
	}
	if !slices.Contains([]string{"cv", "cover_letter"}, in.Kind) {
		return invalid("kind must be cv or cover_letter")
	}
	if !slices.Contains([]string{"draf", "terbit"}, in.Status) {
		return invalid("status must be draf or terbit")
	}
	return nil
}

// AddDocument links a document to an application.
func (s *Service) AddDocument(ctx context.Context, actor, appID string, in DocumentInput) (store.Document, error) {
	var out store.Document
	if err := in.validate(); err != nil {
		return out, err
	}
	err := s.run(ctx, actor, func(u *unit) error {
		if err := u.liveApp(appID); err != nil {
			return err
		}
		var err error
		if out, err = u.q.CreateDocument(u.ctx, store.CreateDocumentParams{
			ID: store.NewID(), ApplicationID: appID, Kind: in.Kind, SourcePath: trimmed(in.SourcePath), ResumeID: trimmed(in.ResumeID), Status: in.Status,
		}); err != nil {
			return err
		}
		return u.record("document.added", appID, "document_id", out.ID)
	})
	return out, err
}

func (s *Service) editDocument(ctx context.Context, actor, id string, version int64, restoring bool, kind string,
	edit func(*unit, *store.Document)) (store.Document, error) {
	var out store.Document
	err := s.run(ctx, actor, func(u *unit) error {
		d, err := load(u, u.q.GetDocument, "document", id)
		if err != nil {
			return err
		}
		if err := check("document:"+id, d.DeletedAt, restoring, d.Version, version); err != nil {
			return err
		}
		if err := u.liveApp(d.ApplicationID); err != nil {
			return err
		}
		edit(u, &d)
		if out, err = u.q.SaveDocument(u.ctx, store.SaveDocumentParams{
			ID: d.ID, Kind: d.Kind, SourcePath: d.SourcePath, ResumeID: d.ResumeID, Status: d.Status, DeletedAt: d.DeletedAt,
		}); err != nil {
			return err
		}
		return u.record(kind, d.ApplicationID, "document_id", d.ID)
	})
	return out, err
}

// UpdateDocument replaces the content of a document.
func (s *Service) UpdateDocument(ctx context.Context, actor, id string, version int64, in DocumentInput) (store.Document, error) {
	if err := in.validate(); err != nil {
		return store.Document{}, err
	}
	return s.editDocument(ctx, actor, id, version, false, "document.updated", func(_ *unit, d *store.Document) {
		d.Kind, d.SourcePath, d.ResumeID, d.Status = in.Kind, trimmed(in.SourcePath), trimmed(in.ResumeID), in.Status
	})
}

// DeleteDocument soft-deletes a document.
func (s *Service) DeleteDocument(ctx context.Context, actor, id string, version int64) (store.Document, error) {
	return s.editDocument(ctx, actor, id, version, false, "document.deleted", func(u *unit, d *store.Document) { d.DeletedAt = text(u.now) })
}

// RestoreDocument undoes DeleteDocument.
func (s *Service) RestoreDocument(ctx context.Context, actor, id string, version int64) (store.Document, error) {
	return s.editDocument(ctx, actor, id, version, true, "document.restored", func(_ *unit, d *store.Document) { d.DeletedAt = sql.NullString{} })
}
