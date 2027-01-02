package node

import "testing"

func TestLayoutByName(t *testing.T) {
	for name, want := range map[string]string{"": "standard", "standard": "standard", "k3s": "k3s"} {
		if got, err := LayoutByName(name); err != nil || got.Name != want {
			t.Fatal(name, got.Name, err)
		}
	}
	if _, err := LayoutByName("K3S"); err == nil {
		t.Fatal("unknown layout accepted")
	}
}
