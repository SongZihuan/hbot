package contract

import "errors"

var (
	// ErrNotFound indicates a requested resource, tool, checkpoint, or record does not exist.
	ErrNotFound = errors.New("contract: not found")
	// ErrInvalidConfig indicates a configuration struct failed validation.
	ErrInvalidConfig = errors.New("contract: invalid config")
	// ErrBudgetExceeded indicates a reasoning loop exceeded its step, token, or time budget.
	ErrBudgetExceeded = errors.New("contract: budget exceeded")
	// ErrUnsupported indicates a provider or capability is not supported in this build or endpoint.
	ErrUnsupported = errors.New("contract: unsupported")
	// ErrClosed indicates an operation was attempted on a closed instance or transport.
	ErrClosed = errors.New("contract: closed")
)
