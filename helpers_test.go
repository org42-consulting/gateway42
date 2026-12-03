package main

import "net/http"

// panicOn returns a handler that panics after running setup, which lets each
// test put the response into a particular state first.
func panicOn(setup func(http.ResponseWriter)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setup != nil {
			setup(w)
		}
		panic("boom")
	})
}
