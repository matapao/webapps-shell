package resources

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

type testHandle struct{ closed atomic.Int32 }

func (h *testHandle) Active() bool { return h.closed.Load() == 0 }
func (h *testHandle) Close()       { h.closed.Add(1) }

func open(Identity) (Handle, error) { return new(testHandle), nil }

func TestAllocationScopeAndRetirement(t *testing.T) {
	var r Registry
	defer r.Close()
	a := Scope{App: "one", Installation: "first"}
	b := Scope{App: "two", Installation: "first"}
	reinstall := Scope{App: "one", Installation: "second"}
	spec := Spec{Name: "work", Kind: "connector", Target: "read"}
	id, err := r.Allocate(a, spec, open)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []Scope{b, reinstall} {
		if _, err := r.Allocate(s, spec, open); err != nil {
			t.Fatal(err)
		}
		if r.Lookup(s.Identity(id.ID)) != nil || r.Release(s.Identity(id.ID)) {
			t.Fatal("instance crossed scope")
		}
	}
	x, y := new(testHandle), new(testHandle)
	doneX, doneY := r.Track(a, x), r.Track(b, y)
	if len(r.List(a)) != 1 {
		t.Fatal("transient use appeared in list")
	}
	r.Retire("one", func(h Handle) bool { return h == x })
	doneX()
	if x.closed.Load() != 1 || !y.Active() || r.Lookup(a.Identity(id.ID)) == nil {
		t.Fatal("selective retirement failed")
	}
	r.Retire("one", nil)
	if len(r.List(a))+len(r.List(reinstall)) != 0 || len(r.List(b)) != 1 {
		t.Fatal("retired wrong installations")
	}
	r.Close()
	doneY()
	if y.closed.Load() != 1 || len(r.List(b)) != 0 {
		t.Fatal("shutdown left active instances")
	}
	if _, err := r.Allocate(a, spec, open); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestConcurrentAllocationAndBudget(t *testing.T) {
	var r Registry
	defer r.Close()
	scope := Scope{App: "one"}
	spec := Spec{Name: "same", Kind: "connector", Target: "tool"}
	var wg sync.WaitGroup
	var successes atomic.Int32
	for range MaxPerApp {
		wg.Go(func() {
			if _, err := r.Allocate(scope, spec, open); err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrExists) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("allocated %d duplicates", successes.Load())
	}
	old := scope.Identity(r.List(scope)[0].ID)
	for i := 1; i < MaxPerApp; i++ {
		if _, err := r.Allocate(scope, Spec{Kind: "https", Name: fmt.Sprint(i), Target: "grant"}, open); err != nil {
			t.Fatal(err)
		}
	}
	other := Spec{Kind: "https", Name: spec.Name, Target: "grant"}
	if _, err := r.Allocate(scope, other, open); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	if _, err := r.Allocate(Scope{App: "two"}, spec, open); err != nil {
		t.Fatal(err)
	}
	r.Lookup(old).Close() // grant withdrawn by the adapter
	info, err := r.Allocate(scope, spec, open)
	if err != nil || info.ID == old.Instance || r.Lookup(old) != nil || r.Release(old) {
		t.Fatal("withdrawn instance revived", err)
	}
	if !r.Release(scope.Identity(info.ID)) || r.Release(scope.Identity(info.ID)) {
		t.Fatal("release was not single-use")
	}
}

func TestRetireWhileAllocating(t *testing.T) {
	var r Registry
	defer r.Close()
	scope := Scope{App: "a"}
	spec := Spec{Kind: "connector", Name: "work", Target: "tool"}
	h := new(testHandle)
	_, err := r.Allocate(scope, spec, func(id Identity) (Handle, error) {
		if len(r.List(scope)) != 0 || r.Lookup(id) != nil || r.Release(id) {
			t.Fatal("exposed a provisional handle")
		}
		if _, err := r.Allocate(scope, spec, func(Identity) (Handle, error) {
			t.Fatal("duplicate allocation reached the adapter")
			return nil, ErrUnavailable
		}); !errors.Is(err, ErrExists) {
			t.Fatal(err)
		}
		r.Retire(scope.App, nil)
		return h, nil
	})
	if !errors.Is(err, ErrUnavailable) || h.Active() {
		t.Fatal("published after retirement", err)
	}
	if _, err := r.Allocate(scope, spec, func(Identity) (Handle, error) { return nil, ErrUnavailable }); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := r.Allocate(scope, spec, open); err != nil {
		t.Fatal("failed allocation reserved the name", err)
	}
}
