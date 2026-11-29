package directory

import "context"

const (
	// Topic invalidates all public views after a host-wide change.
	Topic           = "rooms"
	ModeTopicPrefix = "rooms:mode:"
)

func ModeTopic(mode string) string { return ModeTopicPrefix + mode }

// MarkModeChanged records a committed public change without locking a global revision.
func MarkModeChanged(ctx context.Context, writer statementWriter, mode string) error {
	return markChanged(ctx, writer, ModeTopic(mode))
}

func markChanged(ctx context.Context, writer statementWriter, topic string) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO live_topics (topic) VALUES ($1)
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, topic)
	return err
}
