package handler

// FillSemaphore fills the handler's concurrency semaphore to its full capacity
// and returns a drain function that releases all slots.
// Only for use in tests; never call in production code.
func (h *HTTPHandler) FillSemaphore() func() {
	for i := 0; i < cap(h.sem); i++ {
		h.sem <- struct{}{}
	}
	return func() {
		for i := 0; i < cap(h.sem); i++ {
			<-h.sem
		}
	}
}
