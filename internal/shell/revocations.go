package shell

import (
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// A settings edit may both remove and add access. On a failed write only
// the removals are applied. Save this restricted state separately so the
// old permissions cannot be restored by a restart. Retry the main file.
func (r *registry) restrictOnFailure(key string, old, next *connection, cause error) error {
	if old == nil {
		return cause
	}
	switch {
	case next == nil:
		delete(r.conns, key)
	case old.Enabled && !next.Enabled || next.Generation != old.Generation && (old.Token != nil || old.Enabled || len(old.Apps) != 0 || r.signIns[key] != nil):
		c := *old
		c.Enabled, c.Apps, c.Token, c.Generation = false, nil, nil, randID()
		c.Revision++
		r.conns[key] = &c
	default:
		c := *old
		c.Apps = slices.DeleteFunc(slices.Clone(old.Apps), func(app string) bool { return !slices.Contains(next.Apps, app) })
		if len(c.Apps) == len(old.Apps) {
			return cause
		}
		c.Revision++
		r.conns[key] = &c
		if c.sharing != nil {
			c.sharing.Store(int64(c.Revision))
		}
		r.cancelSignIn(key)
		return r.saveFallback(cause)
	}
	r.cancelSignIn(key)
	return r.saveFallback(errors.Join(cause, r.g.Replace(key, nil, nil)))
}

func (r *registry) saveFallback(cause error) error {
	r.retrySave()
	b, err := json.Marshal(r.sorted())
	if err == nil {
		err = writeAtomic(r.fallback, b)
	}
	return errors.Join(cause, err)
}

func (r *registry) retrySave() {
	if r.retrying {
		return
	}
	r.retrying = true
	time.AfterFunc(time.Minute, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.retrying = false
		if r.ctx.Err() == nil {
			if err := r.save(); err != nil {
				r.retrySave()
			}
		}
	})
}
