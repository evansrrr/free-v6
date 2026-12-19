package usbshare

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const testUUID = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"

func TestClashProfileRoutesEverythingToLocalVless(t *testing.T) {
	profile := ClashProfile(testUUID)
	for _, want := range []string{
		"proxies:\n",
		"  - name: FreeV6-USB\n",
		"    type: vless\n",
		"    server: 127.0.0.1\n",
		"    port: 17891\n",
		"    uuid: " + testUUID + "\n",
		"    network: tcp\n",
		"    udp: true\n",
		"    tls: false\n",
		"proxy-groups:\n",
		"      - FreeV6-USB\n",
		"rules:\n  - MATCH,FreeV6\n",
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("clash profile missing %q\n%s", want, profile)
		}
	}
	// Full-tunnel on purpose: no CN/direct bypass rules may leak domestic traffic.
	if strings.Contains(profile, "DIRECT") || strings.Contains(profile, "GEOIP") || strings.Contains(profile, "geosite") {
		t.Fatalf("clash profile must not bypass any traffic:\n%s", profile)
	}
	if ClashProfile("not-a-uuid") != "" {
		t.Fatal("invalid uuid must yield an empty profile")
	}
}

func TestProfileURLAndClashDeepLink(t *testing.T) {
	url := ProfileURL(testUUID)
	wantURL := "http://127.0.0.1:17892/api/v1/usb-share/clash.yaml?key=" + testUUID
	if url != wantURL {
		t.Fatalf("ProfileURL = %q, want %q", url, wantURL)
	}
	link := ClashDeepLink(url)
	if !strings.HasPrefix(link, "clash://install-config?url=") {
		t.Fatalf("deep link = %q", link)
	}
	if strings.Contains(link, "://127.0.0.1") || !strings.Contains(link, "127.0.0.1%3A17892") {
		t.Fatalf("profile url must be query-escaped in the deep link, got %q", link)
	}
}

func TestReverseToMapsDistinctPorts(t *testing.T) {
	var got []string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		got = append([]string{name}, args...)
		return "17892\n", nil
	}
	if err := ReverseTo(context.Background(), "adb.exe", runner, "3e6c7564", ProfilePort, 19999); err != nil {
		t.Fatalf("ReverseTo: %v", err)
	}
	want := []string{"adb.exe", "-s", "3e6c7564", "reverse", "--no-rebind", "tcp:17892", "tcp:19999"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
}

func TestOpenDeepLinkTargetsPackage(t *testing.T) {
	var got []string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		got = append([]string{name}, args...)
		return "Starting: Intent { act=android.intent.action.VIEW dat=clash://install-config?... }\n", nil
	}
	link := ClashDeepLink(ProfileURL(testUUID))
	if err := OpenDeepLink(context.Background(), "adb", runner, "3e6c7564", "com.follow.clash", link); err != nil {
		t.Fatalf("OpenDeepLink: %v", err)
	}
	joined := strings.Join(got, " ")
	for _, want := range []string{"-s 3e6c7564 shell am start", "android.intent.action.VIEW", "-d '" + link + "'", "-p com.follow.clash"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("intent args missing %q: %v", want, got)
		}
	}
	bad := func(context.Context, string, ...string) (string, error) {
		return "Error: Activity not started, unable to resolve Intent\n", nil
	}
	if err := OpenDeepLink(context.Background(), "adb", bad, "3e6c7564", "com.follow.clash", link); err == nil {
		t.Fatal("am start error output must be surfaced")
	}
}
