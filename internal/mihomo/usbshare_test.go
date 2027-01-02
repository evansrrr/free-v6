package mihomo

import (
	"strings"
	"testing"

	"github.com/yourname/freev6/internal/usbshare"
	"gopkg.in/yaml.v3"
)

const testUSBShareUUID = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"

func TestRenderUSBShareAddsLoopbackVlessListener(t *testing.T) {
	device := chainTestDevice()
	config, err := RenderWithOptions(device, RenderOptions{
		Mode:     ModeRule,
		USBShare: &USBShareInbound{Port: usbshare.Port, UUID: testUSBShareUUID},
	})
	if err != nil {
		t.Fatalf("RenderWithOptions: %v", err)
	}
	for _, want := range []string{
		"\nlisteners:\n",
		"  - name: usb-vless\n",
		"    type: vless\n",
		"    listen: 127.0.0.1\n",
		"    port: 17891\n",
		"    udp: true\n",
		"    allow-insecure: true\n",
		"      - username: freev6\n",
		"        uuid: " + testUSBShareUUID + "\n",
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("config missing %q", want)
		}
	}
	// The appended block must keep the whole file valid YAML: `listeners` is a
	// top-level key alongside rules, not swallowed by the rule list.
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(config), &doc); err != nil {
		t.Fatalf("rendered config is not valid YAML: %v", err)
	}
	listeners, ok := doc["listeners"].([]any)
	if !ok || len(listeners) != 1 {
		t.Fatalf("listeners = %#v, want one entry", doc["listeners"])
	}
	entry, ok := listeners[0].(map[string]any)
	if !ok || entry["type"] != "vless" || entry["listen"] != "127.0.0.1" {
		t.Fatalf("unexpected listener entry: %#v", listeners[0])
	}
	if rules, ok := doc["rules"].([]any); !ok || len(rules) == 0 {
		t.Fatalf("rules must survive the appended block, got %#v", doc["rules"])
	}
}

func TestRenderWithoutUSBShareIsUnchanged(t *testing.T) {
	device := chainTestDevice()
	plain, err := Render(device)
	if err != nil {
		t.Fatal(err)
	}
	withOptions, err := RenderWithOptions(device, RenderOptions{Mode: ModeRule})
	if err != nil {
		t.Fatal(err)
	}
	if plain != withOptions {
		t.Fatal("nil USBShare must keep the rendered config byte-identical")
	}
	if strings.Contains(plain, "listeners:") || strings.Contains(plain, "type: vless") {
		t.Fatal("USB listener must not be rendered unless enabled")
	}
}

func TestRenderRejectsBadUSBShareOptions(t *testing.T) {
	device := chainTestDevice()
	cases := []struct {
		name string
		in   *USBShareInbound
	}{
		{"empty uuid", &USBShareInbound{Port: usbshare.Port, UUID: ""}},
		{"bad uuid", &USBShareInbound{Port: usbshare.Port, UUID: "not-a-uuid"}},
		{"zero port", &USBShareInbound{Port: 0, UUID: testUSBShareUUID}},
		{"port too large", &USBShareInbound{Port: 70000, UUID: testUSBShareUUID}},
	}
	for _, tc := range cases {
		if _, err := RenderWithOptions(device, RenderOptions{Mode: ModeRule, USBShare: tc.in}); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
}

func TestRenderUSBShareTrimsUUID(t *testing.T) {
	config, err := RenderWithOptions(chainTestDevice(), RenderOptions{
		Mode:     ModeRule,
		USBShare: &USBShareInbound{Port: usbshare.Port, UUID: "\n  " + testUSBShareUUID + "  \n"},
	})
	if err != nil {
		t.Fatalf("RenderWithOptions: %v", err)
	}
	if !strings.Contains(config, "        uuid: "+testUSBShareUUID+"\n") {
		t.Fatalf("rendered uuid must be trimmed onto the same indented line")
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(config), &doc); err != nil {
		t.Fatalf("padded uuid must not break YAML: %v", err)
	}
}
