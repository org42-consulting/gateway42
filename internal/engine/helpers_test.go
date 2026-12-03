package engine

import "testing"

// memSettings is an in-memory Settings, standing in for the database.
type memSettings map[string]string

func (m memSettings) Setting(key string) (string, bool, error) {
	v, ok := m[key]
	return v, ok, nil
}

func (m memSettings) SetSetting(key, value string) error {
	m[key] = value
	return nil
}

// reg is the registry under test, set by withRegistry. No test in this
// package runs in parallel.
var reg *Registry

// withRegistry gives the test a fresh, empty Registry backed by memSettings.
func withRegistry(t *testing.T) *Registry {
	t.Helper()
	reg = New(Options{Settings: memSettings{}})
	t.Cleanup(func() { reg = nil })
	return reg
}
