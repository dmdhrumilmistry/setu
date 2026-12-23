package main

// isolateSecrets does nothing on Windows, which cannot replace a running
// process. Another process of the same account can read this one's memory
// there anyway; SECURITY.md says so and recommends the prompt instead.
func isolateSecrets([]string) {}
