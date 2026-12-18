package service

// releaseInitialBody settles the deferred hash of the first attempt's body and
// drops the reference. Upstream v0.2.30 keeps the rewritten body in the retry
// state until a retry or remember needs its hash; gptniubi returns that body's
// memory budget once the upstream accepts the request (early release), so the
// state must not keep it alive for the rest of a long stream. The hash is kept,
// so a later retry still recognizes the first body.
func (s *openAIResponsesRejectedFieldRetryState) releaseInitialBody() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInitialHashLocked()
}
