// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"sync/atomic"

	"go.opentelemetry.io/otel/baggage"
)

type baggageGLSFuncs struct {
	swap func(any) any
	load func() any
}

var baggageGLS = baggageGLSFuncs{ //nolint:gochecknoglobals // installed by the generated package init.
	swap: func(any) any { return nil },
	load: func() any { return nil },
}

// registerBaggageGLSFuncs installs the callbacks generated in this package's
// init. Other packages use the callbacks after runtime package initialization.
func registerBaggageGLSFuncs(swap func(any) any, load func() any) {
	baggageGLS = baggageGLSFuncs{swap: swap, load: load}
}

// baggageScopeState is shared by a scope and all of its inherited goroutines.
// It deliberately has no link to the owner token or its restoration chain.
type baggageScopeState struct {
	baggage atomic.Pointer[baggage.Baggage]
	ended   atomic.Bool
}

// Clone implements the compiler-runtime GLS clone contract. Returning nil for
// an ended state prevents newly spawned goroutines from inheriting stale data.
func (state *baggageScopeState) Clone() any {
	if state == nil || state.ended.Load() {
		return nil
	}
	return state
}

// BaggageScope is the owner-only token used to restore the prior local scope.
// Its shared state is separate so child goroutines cannot retain this token.
type BaggageScope struct {
	previous any // Owner-local restoration chain; Clone propagates only state.
	state    *baggageScopeState
}

// Clone implements the compiler-runtime GLS clone contract for an owner scope.
func (scope *BaggageScope) Clone() any {
	if scope == nil {
		return nil
	}
	return scope.state.Clone()
}

// BeginBaggageScope installs an immutable baggage snapshot for the current
// goroutine. An empty scope is installed only to mask a live outer scope.
func BeginBaggageScope(b baggage.Baggage) *BaggageScope {
	previous := baggageGLS.load()
	live := livePrevious(previous)
	if live != previous {
		baggageGLS.swap(live)
		previous = live
	}

	if b.Len() == 0 {
		switch scope := previous.(type) {
		case *BaggageScope:
			if scope == nil || scope.state == nil {
				return nil
			}
		case *baggageScopeState:
			if scope == nil || scope.baggage.Load() == nil {
				return nil
			}
		default:
			return nil
		}
	}

	scope := &BaggageScope{
		previous: previous,
		state:    &baggageScopeState{},
	}
	if b.Len() > 0 {
		snapshot := new(baggage.Baggage)
		*snapshot = b
		scope.state.baggage.Store(snapshot)
	}
	baggageGLS.swap(scope)
	return scope
}

// EndBaggageScope invalidates this scope in every inherited goroutine and
// releases its snapshot. When called by the attaching goroutine it restores
// the prior live scope. A later lookup on that goroutine performs the same
// restoration if another goroutine ended the scope first.
func EndBaggageScope(scope *BaggageScope) {
	if scope == nil || scope.state == nil || !scope.state.ended.CompareAndSwap(false, true) {
		return
	}
	scope.state.baggage.Store(nil)
	if current := baggageGLS.load(); current == scope {
		previous := livePrevious(scope.previous)
		baggageGLS.swap(previous)
		scope.previous = nil
	}
}

// GetBaggageFromGLS returns the active implicit baggage for the current
// goroutine. It prunes ended local scopes and returns empty baggage for stale
// inherited state. Callers with an explicit context must use
// baggage.FromContext instead so an explicit empty context remains authoritative.
func GetBaggageFromGLS() baggage.Baggage {
	current := baggageGLS.load()
	live := livePrevious(current)
	if live != current {
		baggageGLS.swap(live)
	}

	state := baggageState(live)
	if state == nil {
		return baggage.Baggage{}
	}
	snapshot := state.baggage.Load()
	if snapshot == nil || state.ended.Load() {
		return baggage.Baggage{}
	}
	return *snapshot
}

func baggageState(value any) *baggageScopeState {
	switch scope := value.(type) {
	case *BaggageScope:
		if scope != nil {
			return scope.state
		}
	case *baggageScopeState:
		return scope
	}
	return nil
}

func livePrevious(value any) any {
	for {
		switch scope := value.(type) {
		case *BaggageScope:
			if scope == nil || scope.state == nil || !scope.state.ended.Load() {
				return value
			}
			// Only the owner stores BaggageScope in GLS; children receive state.
			value, scope.previous = scope.previous, nil
		case *baggageScopeState:
			if scope == nil || !scope.ended.Load() {
				return value
			}
			// Inherited states have no owner restoration chain.
			return nil
		default:
			return value
		}
	}
}
