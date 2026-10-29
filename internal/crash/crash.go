package crash

import (
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
)

const Reason = "internal error"

type Error struct {
	value string
	stack string
}

func Catch(fn func() error) error {
	var err error
	if panicked := capture(func() { err = fn() }); panicked != nil {
		return panicked
	}
	return err
}

func Guard(log *slog.Logger, msg string, fn func()) {
	if panicked := capture(fn); panicked != nil {
		log.Error(msg, panicked.Attrs()...)
	}
}

func capture(fn func()) (panicked *Error) {
	defer func() {
		if v := recover(); v != nil {
			panicked = &Error{value: describe(v), stack: string(debug.Stack())}
		}
	}()
	fn()
	return nil
}

func (e *Error) Error() string {
	return Reason
}

func (e *Error) Attrs() []any {
	return []any{"panic", e.value, "stack", e.stack}
}

func describe(recovered any) string {
	if err, ok := recovered.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("%T", recovered)
}
