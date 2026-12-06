package service

import (
	"context"
	"database/sql"
	"strings"

	"loker/internal/store"
)

// Notify stores a message to Evan. Nothing is sent outside the app.
func (s *Service) Notify(ctx context.Context, actor, body, ref string) (store.Notification, error) {
	var out store.Notification
	if body = strings.TrimSpace(body); body == "" {
		return out, invalid("a notification needs a body")
	}
	err := s.run(ctx, actor, func(u *unit) error {
		var err error
		if out, err = u.q.CreateNotification(u.ctx, store.CreateNotificationParams{ID: store.NewID(), Body: body, Ref: trimmed(ref)}); err != nil {
			return err
		}
		return u.event("notification.created", "notification:"+out.ID, nil)
	})
	return out, err
}

// ReadNotification marks a notification read. UnreadNotification undoes it.
func (s *Service) ReadNotification(ctx context.Context, actor, id string, version int64) (store.Notification, error) {
	return s.markNotification(ctx, actor, id, version, true)
}

// UnreadNotification marks a notification unread again.
func (s *Service) UnreadNotification(ctx context.Context, actor, id string, version int64) (store.Notification, error) {
	return s.markNotification(ctx, actor, id, version, false)
}

func (s *Service) markNotification(ctx context.Context, actor, id string, version int64, read bool) (store.Notification, error) {
	var out store.Notification
	err := s.run(ctx, actor, func(u *unit) error {
		n, err := load(u, u.q.GetNotification, "notification", id)
		if err != nil {
			return err
		}
		if err := check("notification:"+id, n.DeletedAt, false, n.Version, version); err != nil {
			return err
		}
		if n.ReadAt.Valid == read {
			return badMove("the notification is already in that state")
		}
		kind, at := "notification.unread", sql.NullString{}
		if read {
			kind, at = "notification.read", text(u.now)
		}
		if out, err = u.q.SaveNotification(u.ctx, store.SaveNotificationParams{ID: id, ReadAt: at}); err != nil {
			return err
		}
		return u.event(kind, "notification:"+id, nil)
	})
	return out, err
}
