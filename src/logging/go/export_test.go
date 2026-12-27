package logging

// FailRollsAt has every roll of r fail at STEP with CAUSE until the answer is
// called. It is for the tests that stand outside this package, because what they
// put in front of the file (package repeats) imports it.
func (r *RotatingFile) FailRollsAt(step string, cause error) (heal func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disk = failingAt(step, cause).disk()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.disk = systemDisk
	}
}
