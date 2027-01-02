// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/baggage"
)

func setBaggageGLS(t *testing.T, swap func(any) any, load func() any) {
	t.Helper()
	previous := baggageGLS
	t.Cleanup(func() { baggageGLS = previous })
	registerBaggageGLSFuncs(swap, load)
}

func TestBaggageScopeNestedMaskAndRestoration(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)

	outerBaggage, err := baggage.Parse("tenant=outer")
	require.NoError(t, err)
	outer := BeginBaggageScope(outerBaggage)
	require.Equal(t, "outer", GetBaggageFromGLS().Member("tenant").Value())

	inner := BeginBaggageScope(baggage.Baggage{})
	require.NotNil(t, inner, "empty nested scope must mask outer baggage")
	require.Empty(t, GetBaggageFromGLS())
	EndBaggageScope(inner)
	require.Equal(t, "outer", GetBaggageFromGLS().Member("tenant").Value())

	innerBaggage, err := baggage.Parse("tenant=inner")
	require.NoError(t, err)
	inner = BeginBaggageScope(innerBaggage)
	require.Equal(t, "inner", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(inner)
	EndBaggageScope(inner)
	require.Equal(t, "outer", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(outer)
	EndBaggageScope(outer)
	require.Empty(t, GetBaggageFromGLS())
}

func TestBaggageScopeNestedEmptyMasksSurviveOutOfOrderEnd(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)

	outerBaggage, err := baggage.Parse("tenant=A")
	require.NoError(t, err)
	outer := BeginBaggageScope(outerBaggage)
	emptyB := BeginBaggageScope(baggage.Baggage{})
	emptyC := BeginBaggageScope(baggage.Baggage{})

	EndBaggageScope(emptyB)
	require.Empty(t, GetBaggageFromGLS(), "ending B must not expose A while C remains active")
	require.NotNil(t, emptyB.previous, "B must retain its restoration link while C is active")
	EndBaggageScope(emptyC)
	require.Nil(t, emptyB.previous, "pruning ended B must release its restoration link")
	require.Nil(t, emptyC.previous, "ending C must release its restoration link")
	require.Equal(t, "A", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(outer)
	require.Empty(t, GetBaggageFromGLS())
}

func TestBaggageScopeChildDoesNotRestoreOuter(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)

	outerBaggage, err := baggage.Parse("tenant=outer")
	require.NoError(t, err)
	outer := BeginBaggageScope(outerBaggage)
	parentSlot := slot
	innerBaggage, err := baggage.Parse("tenant=inner")
	require.NoError(t, err)
	inner := BeginBaggageScope(innerBaggage)

	child := inner.Clone()
	require.Same(t, inner.state, child)
	slot = child
	require.Equal(t, "inner", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(inner)
	require.Empty(t, GetBaggageFromGLS())
	require.Nil(t, inner.state.baggage.Load(), "ended owner must release its inherited snapshot")
	require.Nil(t, child.(interface{ Clone() any }).Clone(), "ended state must not propagate to new children")

	childBaggage, err := baggage.Parse("tenant=child")
	require.NoError(t, err)
	childScope := BeginBaggageScope(childBaggage)
	require.Equal(t, "child", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(childScope)
	require.Empty(t, GetBaggageFromGLS(), "a child must not restore the owner's unrelated outer scope")

	slot = parentSlot
	require.Equal(t, "outer", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(outer)
}

func TestBaggageScopeOutOfOrderEndDoesNotRestoreEndedOuter(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)

	outerBaggage, err := baggage.Parse("tenant=outer")
	require.NoError(t, err)
	outer := BeginBaggageScope(outerBaggage)
	innerBaggage, err := baggage.Parse("tenant=inner")
	require.NoError(t, err)
	inner := BeginBaggageScope(innerBaggage)
	EndBaggageScope(outer)
	require.Equal(t, "inner", GetBaggageFromGLS().Member("tenant").Value())
	EndBaggageScope(inner)
	EndBaggageScope(inner)
	require.Empty(t, GetBaggageFromGLS())
}

func TestBaggageScopeSnapshotSurvivesEnd(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)

	glsBaggage, err := baggage.Parse("tenant=implicit")
	require.NoError(t, err)
	scope := BeginBaggageScope(glsBaggage)
	defer EndBaggageScope(scope)

	require.Equal(t, "implicit", GetBaggageFromGLS().Member("tenant").Value())
	materialized := GetBaggageFromGLS()
	EndBaggageScope(scope)
	require.Equal(
		t,
		"implicit",
		materialized.Member("tenant").Value(),
		"a baggage value already retrieved from GLS remains an immutable snapshot",
	)
	require.Empty(t, GetBaggageFromGLS(), "future implicit lookups must see termination")
}

func TestBeginEmptyScopeDoesNotAllocateWithoutOuterScope(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)
	require.Zero(t, testing.AllocsPerRun(100, func() {
		if scope := BeginBaggageScope(baggage.Baggage{}); scope != nil {
			EndBaggageScope(scope)
		}
	}))
}

func TestBaggageScopeCloneDoesNotAllocate(t *testing.T) {
	var slot any
	setBaggageGLS(t,
		func(value any) any { previous := slot; slot = value; return previous },
		func() any { return slot },
	)
	bag, err := baggage.Parse("tenant=shared")
	require.NoError(t, err)
	scope := BeginBaggageScope(bag)
	defer EndBaggageScope(scope)

	clone := scope.Clone()
	require.Same(t, scope.state, clone)
	require.Same(t, clone, clone.(interface{ Clone() any }).Clone())
	require.Zero(t, testing.AllocsPerRun(100, func() { scope.Clone() }))
}

func TestBaggageScopeCrossGoroutineEndRestoresOwnerOuterOnly(t *testing.T) {
	var ownerSlot any
	var childSlot any
	var childGoroutine atomic.Bool
	setBaggageGLS(t,
		func(value any) any {
			if childGoroutine.Load() {
				previous := childSlot
				childSlot = value
				return previous
			}
			previous := ownerSlot
			ownerSlot = value
			return previous
		},
		func() any {
			if childGoroutine.Load() {
				return childSlot
			}
			return ownerSlot
		},
	)

	outerBag, err := baggage.Parse("tenant=outer")
	require.NoError(t, err)
	outer := BeginBaggageScope(outerBag)
	innerBag, err := baggage.Parse("tenant=inner")
	require.NoError(t, err)
	inner := BeginBaggageScope(innerBag)
	childSlot = inner.Clone()

	childGoroutine.Store(true)
	ended := make(chan struct{})
	go func() {
		EndBaggageScope(inner)
		close(ended)
	}()
	<-ended
	require.Empty(t, GetBaggageFromGLS(), "the inherited child must not restore outer owner baggage")
	childSlot = inner.Clone()
	require.Nil(t, childSlot, "a child created after cross-goroutine End must not inherit the ended scope")
	require.Empty(t, GetBaggageFromGLS(), "a newly created child must remain empty before the owner looks up GLS")

	childGoroutine.Store(false)
	require.Equal(
		t,
		"outer",
		GetBaggageFromGLS().Member("tenant").Value(),
		"the owner must restore its live outer scope on lookup",
	)
	require.Nil(t, inner.previous, "owner lookup must release the ended scope's restoration link")
	EndBaggageScope(outer)
	require.Empty(t, GetBaggageFromGLS())
}

func TestBaggageScopeConcurrentLookupAndEnd(t *testing.T) {
	type slotValue struct{ value any }
	var slot atomic.Pointer[slotValue]
	setBaggageGLS(t,
		func(value any) any {
			previous := slot.Swap(&slotValue{value: value})
			if previous == nil {
				return nil
			}
			return previous.value
		},
		func() any {
			value := slot.Load()
			if value == nil {
				return nil
			}
			return value.value
		},
	)

	bag, err := baggage.Parse("tenant=shared")
	require.NoError(t, err)
	scope := BeginBaggageScope(bag)
	slot.Store(&slotValue{value: scope.Clone()})
	start := make(chan struct{})
	ready := make(chan struct{})
	stop := make(chan struct{})
	done := make(chan struct{})
	lookupErr := make(chan string, 1)
	go func() {
		<-start
		first := GetBaggageFromGLS().Member("tenant").Value()
		if first != "shared" {
			lookupErr <- first
			close(ready)
			close(done)
			return
		}
		close(ready)
		for {
			select {
			case <-stop:
				close(done)
				return
			default:
				value := GetBaggageFromGLS().Member("tenant").Value()
				if value != "" && value != "shared" {
					lookupErr <- value
					close(done)
					return
				}
			}
		}
	}()
	close(start)
	<-ready
	EndBaggageScope(scope)
	close(stop)
	<-done
	select {
	case value := <-lookupErr:
		t.Fatalf("unexpected baggage during concurrent termination: %q", value)
	default:
	}
	slot.Store(&slotValue{value: scope})
	require.Empty(t, GetBaggageFromGLS())
	require.Nil(t, scope.state.baggage.Load())
}

func TestBaggageScopeRepeatedCloneHasNoRaceWithEnd(t *testing.T) {
	var slot atomic.Pointer[BaggageScope]
	setBaggageGLS(t,
		func(value any) any {
			var next *BaggageScope
			if value != nil {
				if scope, ok := value.(*BaggageScope); ok {
					next = scope
				}
			}
			return slot.Swap(next)
		},
		func() any { return slot.Load() },
	)
	bag, err := baggage.Parse("tenant=shared")
	require.NoError(t, err)
	scope := BeginBaggageScope(bag)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			for range 1000 {
				clone := scope.Clone()
				if state, ok := clone.(*baggageScopeState); ok {
					_ = state.baggage.Load()
				}
			}
		})
	}
	close(start)
	EndBaggageScope(scope)
	wg.Wait()
	require.Nil(t, scope.state.baggage.Load())
}
