package version

import (
	"runtime"
	"testing"
)

func TestAssetOSInTermux(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		t.Skip("Termux only exists on Android")
	}
	t.Setenv("PREFIX", "/p")
	t.Setenv("ANDROID_ROOT", "/system")
	if got := assetOS(); got != "android" {
		t.Fatalf("assetOS in Termux = %q", got)
	}
}
