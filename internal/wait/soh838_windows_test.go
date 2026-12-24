package wait

import "testing"

func soh838Pipe(t *testing.T, name string) string {
	t.Helper()
	t.Skip("Windows has no pipe files")
	return name
}
