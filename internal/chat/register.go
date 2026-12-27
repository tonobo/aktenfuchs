// Package chat answers questions about documents.
//
// A turn is a loop: ask the model, run the tools it wants, ask again. What the
// model gets is made anew from the stored messages before every single request,
// see turn.request: documents that may no longer go to the provider are taken
// out, and so is every answer written after reading them.
package chat

import (
	"context"
	"time"

	"aktenfuchs/internal/app"
)

type service struct {
	app  *app.App
	now  func() time.Time
	life context.Context // ends when the process is about to stop
	// How long a question waits for other answers in its chat and in others.
	chatPatience, userPatience time.Duration
}

// Register adds the module to the application.
func Register(a *app.App) error {
	life, end := context.WithCancel(context.Background())
	s := &service{app: a, now: time.Now, life: life, chatPatience: chatPatience, userPatience: userPatience}
	// The server waits for open requests, but not for long. So answers end early
	// and are stored as stopped.
	a.Background(app.RoleWeb, "chat", func(ctx context.Context) error { <-ctx.Done(); end(); return nil })
	a.Jobs.Every("chat.forget", forgetEvery, s.forget)
	a.Handle("GET /chats", s.list)
	a.Handle("POST /chats", s.create)
	a.Handle("GET /chats/{id}", s.show)
	a.Handle("PATCH /chats/{id}", s.change)
	a.Handle("DELETE /chats/{id}", s.remove)
	a.Handle("POST /chats/{id}/messages", s.send, app.Streaming())
	a.Handle("POST /chats/{id}/regenerate", s.regenerate, app.Streaming())
	a.Handle("POST /chats/{id}/actions/{actionId}", s.decide)
	a.Handle("POST /chats/{id}/actions/{actionId}/undo", s.undo)
	return nil
}
