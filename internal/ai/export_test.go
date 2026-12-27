package ai

import (
	"time"

	"aktenfuchs/internal/app"
)

// SetTimeouts shortens the waits.
func SetTimeouts(a *app.App, answer, idle time.Duration) {
	a.Services.AI().(*service).times = timeouts{answer: answer, idle: idle, retry: 5 * time.Millisecond}
}
