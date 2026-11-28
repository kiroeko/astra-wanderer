package backend

import (
	"context"
	"crypto/rand"
)

type operationTraceKey struct{}

// OperationTraceID returns the host-generated correlation identifier for a
// registered operation. It contains no caller or authorization information.
func OperationTraceID(ctx context.Context) string {
	id, _ := ctx.Value(operationTraceKey{}).(string)
	return id
}

func withOperationTrace(ctx context.Context) context.Context {
	if OperationTraceID(ctx) != "" {
		return ctx
	}
	return context.WithValue(ctx, operationTraceKey{}, rand.Text())
}

func validOperationTrace(id string) bool {
	if len(id) != 26 {
		return false
	}
	for _, character := range id {
		if (character < 'A' || character > 'Z') && (character < '2' || character > '7') {
			return false
		}
	}
	return true
}
