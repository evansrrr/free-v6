//go:build windows

package network

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 手写的多行脚本（切换/还原/恢复/探测）必须能通过解析器 —— 语法错误只会在
// 真机执行到那一刻才暴露（热点共享现场故障代价高），这里提前拦。只解析不
// 执行：真实执行会重启系统热点，测试绝不允许。
//
// ⚠️ 写 .ps1 必须带 UTF-8 BOM：Windows PowerShell 5.1 的 ParseFile 对
// 无 BOM 文件按系统 ANSI 代码页解码 —— 中文开发机(936/65001)能过，GitHub
// CI 英文 runner(1252) 会把中文注释/字符串解成乱码并连锁报引号错误
// （CI 实测：Unexpected token '¹ç½‘å…³...'）。BOM 让任何代码页都按 UTF-8。
// 真实运行不受影响：helper 走 -Command 命令行参数，无文件解码环节。
func TestWinRTPowerShellScriptsParse(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	scripts := map[string]string{
		"switch":  BuildWinRTSwitchScript("WLAN"),
		"restore": BuildWinRTRestoreScript("WLAN"),
		"recover": BuildWinRTRecoverScript("WLAN"),
		"probe":   BuildWinRTProfileProbeScript(),
	}
	for name, script := range scripts {
		file := filepath.Join(t.TempDir(), name+".ps1")
		if err := os.WriteFile(file, append([]byte(utf8BOM), script...), 0o600); err != nil {
			t.Fatal(err)
		}
		check := fmt.Sprintf(
			"$errs=$null; [void][System.Management.Automation.Language.Parser]::ParseFile('%s',[ref]$null,[ref]$errs); if ($errs.Count -gt 0) { $errs | ForEach-Object { $_.Message }; exit 1 }",
			file)
		output, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", check).CombinedOutput()
		if err != nil {
			t.Fatalf("%s script has syntax errors: %v\n%s\n--- script ---\n%s", name, err, output, script)
		}
	}
}

// TestWinRTHeatHelpersTreatOnlineGatewayAsRunningHotspot 只执行共享判定函数
// （winRTHeatHelpers）：manager 是内存假对象，Get-NetIPAddress 被同名函数替代，
// 不执行切换/还原脚本，不读取真实网卡，也不触碰任何 tethering 状态。
//
// 回归：缓存的两个 manager 只覆盖本次切换涉及的连接配置。真实热点挂在另一条
// 配置上时两者都报 Off，旧判定会让 Test-HeatUp 忽略活着的网关 —— 切换
// preflight 拒绝可恢复的热点、还原报 not-running 而不拉起。在线网关必须覆盖
// 缓存的 Off/读空；同时缓存 On 的常快路径不能退回去查网关，单独读到 InTransition
// 等过渡态或 Unknown 时也不查网关、不被改写，真正关闭时仍要能让 Test-HeatDown 成立。
func TestWinRTHeatHelpersTreatOnlineGatewayAsRunningHotspot(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	harness := `
$ErrorActionPreference = 'Stop'
$gateway = ` + psQuote(DefaultHotspotGateway) + `
$script:FakeGatewayOnline = $false
$script:GatewayProbes = 0
function Get-NetIPAddress {
  [CmdletBinding()]
  param([string]$AddressFamily)
  $script:GatewayProbes++
  if ($script:FakeGatewayOnline) {
    [pscustomobject]@{ IPAddress = $gateway }
  }
}
` + winRTHeatHelpers + `
function Invoke-HeatCase {
  param([string]$Name, [object[]]$States, [bool]$Online)
  $script:FakeGatewayOnline = $Online
  $script:GatewayProbes = 0
  $heatMgrs = @()
  foreach ($state in $States) {
    if ($null -eq $state) { $heatMgrs += $null }
    else { $heatMgrs += [pscustomobject]@{ TetheringOperationalState = [string]$state } }
  }
  $st = [string](Get-HeatState)
  $up = [bool](Test-HeatUp)
  $down = [bool](Test-HeatDown)
  Write-Output ($Name + '|' + $st + '|' + $up + '|' + $down + '|' + $script:GatewayProbes)
}
Invoke-HeatCase 'cached-on' @('On', 'Off') $false
Invoke-HeatCase 'second-cached-on' @('Off', 'On') $false
Invoke-HeatCase 'cached-off-live-gateway' @('Off', 'Off') $true
Invoke-HeatCase 'mixed-cached-off-live-gateway' @('Off', $null) $true
Invoke-HeatCase 'cached-off-no-gateway' @('Off', 'Off') $false
Invoke-HeatCase 'unknown-cached-live-gateway' @($null, $null) $true
Invoke-HeatCase 'unknown-cached-no-gateway' @($null, $null) $false
Invoke-HeatCase 'transitional-no-gateway' @('InTransition', 'Off') $false
Invoke-HeatCase 'transitional-live-gateway' @('InTransition', 'Off') $true
Invoke-HeatCase 'unknown-live-gateway' @('Unknown', 'Off') $true
Invoke-HeatCase 'transitional-with-cached-on-live-gateway' @('InTransition', 'On') $true
Invoke-HeatCase 'mix-off-and-in-transition-live-gateway' @('Off', 'InTransition') $true
`
	file := filepath.Join(t.TempDir(), "heat-helpers.ps1")
	if err := os.WriteFile(file, append([]byte(utf8BOM), harness...), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(
		"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("heat helper harness failed: %v\n%s\n--- harness ---\n%s", err, output, harness)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n")
	type expectation struct {
		state    string
		up, down bool
		probe    string // "never": no gateway probe; "used": gateway was consulted
	}
	want := map[string]expectation{
		"cached-on":                     {"On", true, false, "never"},
		"second-cached-on":              {"On", true, false, "never"},
		"cached-off-live-gateway":       {"On", true, false, "used"},
		"mixed-cached-off-live-gateway": {"On", true, false, "used"},
		"cached-off-no-gateway":         {"Off", false, true, "used"},
		"unknown-cached-live-gateway":   {"On", true, false, "used"},
		"unknown-cached-no-gateway":     {"", false, true, "used"},
		"transitional-no-gateway":       {"InTransition", false, false, "never"},
		"transitional-live-gateway":     {"InTransition", false, false, "never"},
		"unknown-live-gateway":          {"Unknown", false, false, "never"},
		// 任一缓存候选报 On 旧逻辑就返回 On，即使另一个候选仍在 InTransition。
		"transitional-with-cached-on-live-gateway": {"On", true, false, "never"},
		// 首读到的非空状态是 Off、第二个候选还在 InTransition：Off 组仍受网关证据约束。
		"mix-off-and-in-transition-live-gateway": {"On", true, false, "used"},
	}
	if len(lines) != len(want) {
		t.Fatalf("expected %d heat helper results, got %d:\n%s\n--- harness ---\n%s", len(want), len(lines), output, harness)
	}
	seen := 0
	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) != 5 {
			t.Fatalf("malformed heat helper result %q", line)
		}
		name, state, up, down := parts[0], parts[1], parts[2], parts[3]
		expected, ok := want[name]
		if !ok {
			t.Fatalf("unexpected heat helper case %q", name)
		}
		seen++
		gotUp, upErr := strconv.ParseBool(strings.ToLower(up))
		gotDown, downErr := strconv.ParseBool(strings.ToLower(down))
		if upErr != nil || downErr != nil {
			t.Fatalf("%s: non-boolean result up=%q down=%q", name, up, down)
		}
		if state != expected.state || gotUp != expected.up || gotDown != expected.down {
			t.Errorf("%s: got state=%q up=%t down=%t, want state=%q up=%t down=%t", name, state, gotUp, gotDown, expected.state, expected.up, expected.down)
		}
		probes, convErr := strconv.Atoi(parts[4])
		if convErr != nil {
			t.Fatalf("%s: bad gateway probe count %q: %v", name, parts[4], convErr)
		}
		switch expected.probe {
		case "never":
			if probes != 0 {
				t.Errorf("%s: this state must be decided without probing the gateway, got %d probes", name, probes)
			}
		case "used":
			if probes == 0 {
				t.Errorf("%s: gateway probe was never consulted", name)
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("expected %d heat helper cases, saw %d", len(want), seen)
	}
}
