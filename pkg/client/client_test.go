package client

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func TestGVRsUseServedVersion(t *testing.T) {
	for name, gvr := range map[string]struct{ Group, Version, Resource string }{
		"deviation": {deviationGVR.Group, deviationGVR.Version, deviationGVR.Resource},
		"target":    {targetGVR.Group, targetGVR.Version, targetGVR.Resource},
	} {
		if gvr.Version == "" || gvr.Version == runtime.APIVersionInternal {
			t.Errorf("%s GVR uses non-served version %q", name, gvr.Version)
		}
		if gvr.Group != "config.sdcio.dev" {
			t.Errorf("%s GVR group = %q", name, gvr.Group)
		}
	}
}