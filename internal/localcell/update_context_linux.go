//go:build linux

package localcell

import "context"

type updateOperationKey struct{}

// WithUpdateOperation carries the update's operation context through a work or step context.
func WithUpdateOperation(ctx, operation context.Context) context.Context {
	return context.WithValue(ctx, updateOperationKey{}, operation)
}

func updateOperation(ctx context.Context) context.Context {
	if operation, ok := ctx.Value(updateOperationKey{}).(context.Context); ok {
		return operation
	}
	return ctx
}
