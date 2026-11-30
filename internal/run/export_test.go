package run

import "context"

// SetStepWriteHook runs f before each write of a step and before counting the steps of a run; an
// error from f fails that write. Set it before Start.
func SetStepWriteHook(e *Engine, f func(context.Context) error) { e.stepWriteHook = f }

// SetBeforeCallClose runs f before a call of the model closes and before a closed call is inserted.
// Set it before Start.
func SetBeforeCallClose(e *Engine, f func()) { e.callCloseHook = f }
