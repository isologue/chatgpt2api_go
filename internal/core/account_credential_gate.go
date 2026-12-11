package core

import "context"

// Locks exist only while a login or RT rotation is using them. Different
// accounts do not share a fixed-size lock stripe or impose a global limit.
type accountCredentialGate struct {
	token chan struct{}
	refs  int
}

func (n *Native) lockAccountCredentials(ctx context.Context, id string) (func(), error) {
	n.credentialMu.Lock()
	if n.credentialLocks == nil {
		n.credentialLocks = map[string]*accountCredentialGate{}
	}
	gate := n.credentialLocks[id]
	if gate == nil {
		gate = &accountCredentialGate{token: make(chan struct{}, 1)}
		n.credentialLocks[id] = gate
	}
	gate.refs++
	n.credentialMu.Unlock()
	releaseRef := func() {
		n.credentialMu.Lock()
		gate.refs--
		if gate.refs == 0 {
			delete(n.credentialLocks, id)
		}
		n.credentialMu.Unlock()
	}
	select {
	case gate.token <- struct{}{}:
		return func() { <-gate.token; releaseRef() }, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}
