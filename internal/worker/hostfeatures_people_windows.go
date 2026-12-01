package worker

// peopleHostFeatures: a Windows system install runs no --here jobs (its
// service account can't act as the person), so only its own tools count.
func peopleHostFeatures() []string { return nil }
