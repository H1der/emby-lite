package server

import (
	"context"

	"emby-lite/internal/plugin"
	"emby-lite/internal/task"
)

// queueTaskRegistration adapts task.Queue to plugin.TaskRegistration so the
// plugin manager can route plugin-owned background task types into the queue
// while keeping the plugin package free of a task dependency.
type queueTaskRegistration struct {
	queue *task.Queue
}

func newQueueTaskRegistration(q *task.Queue) queueTaskRegistration {
	return queueTaskRegistration{queue: q}
}

// Register implements plugin.TaskRegistration.
func (r queueTaskRegistration) Register(taskType, description string, fn plugin.TaskHandler) {
	if r.queue == nil || fn == nil {
		return
	}
	_ = description
	r.queue.Register(taskType, func(ctx context.Context, payload []byte, report task.ProgressReporter) error {
		return fn(ctx, payload, plugin.ProgressReporter(report))
	})
}
