package webserver

import (
	"fmt"
	"runtime/debug"
)

// recoverTo is deferred at the top of every background goroutine. ServeHTTP
// recovers panics in request handlers, but a panic on a goroutine of its own
// ends the whole process - in the desktop build, the window closes and every
// running job is lost. Analysis runs on data decoded from user-supplied
// demos, so an unexpected shape there must fail one job, not the app.
//
// It logs the panic with its stack and hands a one-line message to onPanic
// (nil when there is no job to mark). It must be deferred directly
// (`defer s.recoverTo(...)`): recover only works in the deferred call itself.
func (s *Server) recoverTo(what string, onPanic func(msg string)) {
	rec := recover()
	if rec == nil {
		return
	}
	s.logger.Printf("panic in %s: %v\n%s", what, rec, debug.Stack())
	if onPanic != nil {
		onPanic(fmt.Sprintf("Unexpected error in %s: %v (details in the app log)", what, rec))
	}
}
