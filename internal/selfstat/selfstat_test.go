package selfstat

import "testing"

func TestReadReportsPlausibleUsage(t *testing.T) {
	u := Read()
	if u.PrivateBytes < 1<<20 || u.PrivateBytes > 8<<30 {
		t.Errorf("private bytes = %d, want between 1 MB and 8 GB", u.PrivateBytes)
	}
	if u.Goroutines < 1 {
		t.Errorf("goroutines = %d", u.Goroutines)
	}
}
