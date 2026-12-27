package chat

import (
	"context"

	"aktenfuchs/internal/app"
)

const LeftOut = leftOut

// Forget runs the job of that name.
func Forget(ctx context.Context, a *app.App) error { return (&service{app: a}).forget(ctx) }
