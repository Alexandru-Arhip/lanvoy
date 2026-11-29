package redfish

import (
	"context"
	"strings"
	"testing"
)

func TestOnlyPathsOnTheInterfaceAreFollowed(t *testing.T) {
	c := New("192.0.2.1", "admin", "secret", "")
	defer c.Close()
	for _, link := range []string{"https://198.51.100.7/redfish/v1/", "//198.51.100.7/redfish/v1/", "redfish/v1/"} {
		var v map[string]any
		err := c.get(context.Background(), link, &v)
		if err == nil || !strings.Contains(err.Error(), "which is no path on it") {
			t.Errorf("%q: %v", link, err)
		}
	}
}
