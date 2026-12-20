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
  $settled = [bool](Test-HeatSettled)
  Write-Output ($Name + '|' + $st + '|' + $up + '|' + $down + '|' + $script:GatewayProbes + '|' + $settled)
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
		// settled 是 Test-HeatSettled 的结论：只有 On、Off（以及读空且网关
		// 也离线的确认关闭）算落定；InTransition/Unknown 永远不算。
		settled bool
	}
	want := map[string]expectation{
		"cached-on":                     {"On", true, false, "never", true},
		"second-cached-on":              {"On", true, false, "never", true},
		"cached-off-live-gateway":       {"On", true, false, "used", true},
		"mixed-cached-off-live-gateway": {"On", true, false, "used", true},
		"cached-off-no-gateway":         {"Off", false, true, "used", true},
		"unknown-cached-live-gateway":   {"On", true, false, "used", true},
		"unknown-cached-no-gateway":     {"", false, true, "used", true},
		"transitional-no-gateway":       {"InTransition", false, false, "never", false},
		"transitional-live-gateway":     {"InTransition", false, false, "never", false},
		"unknown-live-gateway":          {"Unknown", false, false, "never", false},
		// 任一缓存候选报 On 旧逻辑就返回 On，即使另一个候选仍在 InTransition。
		"transitional-with-cached-on-live-gateway": {"On", true, false, "never", true},
		// 首读到的非空状态是 Off、第二个候选还在 InTransition：Off 组仍受网关证据约束。
		"mix-off-and-in-transition-live-gateway": {"On", true, false, "used", true},
	}
	if len(lines) != len(want) {
		t.Fatalf("expected %d heat helper results, got %d:\n%s\n--- harness ---\n%s", len(want), len(lines), output, harness)
	}
	seen := 0
	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) != 6 {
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
		gotSettled, settledErr := strconv.ParseBool(strings.ToLower(parts[5]))
		if upErr != nil || downErr != nil || settledErr != nil {
			t.Fatalf("%s: non-boolean result up=%q down=%q settled=%q", name, up, down, parts[5])
		}
		if state != expected.state || gotUp != expected.up || gotDown != expected.down || gotSettled != expected.settled {
			t.Errorf("%s: got state=%q up=%t down=%t settled=%t, want state=%q up=%t down=%t settled=%t", name, state, gotUp, gotDown, gotSettled, expected.state, expected.up, expected.down, expected.settled)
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

// TestWinRTSettledWaitRetainsTransitionalStateUntilStable 只执行 winRTHeatHelpers
// 里的 Test-HeatSettled / Wait-HeatSettled：假 manager 的 TetheringOperationalState
// 由同名 Start-Sleep 在每次 tick 后推进，Get-NetIPAddress 被内存桩替代。
// 不执行还原/恢复脚本，也不触碰任何真实 tethering 状态。
//
// 回归（CodeRabbit 第二轮）：还原脚本原先直接 `$up = Test-HeatUp`，过渡态 /
// Unknown 时 Test-HeatUp 为 false，被当成「热点本就关着」（not-running），
// RestoreWinRT 返回 nil → cleanup 删掉自愈快照。现在必须等状态落定；等待期间
// 过渡态/Unknown 不查网关、不改写，超时后仍保持原样并由调用方报错。
func TestWinRTSettledWaitRetainsTransitionalStateUntilStable(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	harness := `
$ErrorActionPreference = 'Stop'
$gateway = ` + psQuote(DefaultHotspotGateway) + `
$script:FakeGatewayOnline = $false
$script:GatewayProbes = 0
$script:Sleeps = 0
$script:SleptMs = 0
$script:Sequence = @('On')
$script:Manager = $null
$script:heatMgrs = @()
function Get-NetIPAddress {
  [CmdletBinding()]
  param([string]$AddressFamily)
  $script:GatewayProbes++
  if ($script:FakeGatewayOnline) {
    [pscustomobject]@{ IPAddress = $gateway }
  }
}
function Start-Sleep {
  param([int]$Milliseconds)
  $script:Sleeps++
  $script:SleptMs += $Milliseconds
  $idx = [Math]::Min($script:Sleeps, $script:Sequence.Count - 1)
  $script:Manager.TetheringOperationalState = $script:Sequence[$idx]
}
` + winRTHeatHelpers + `
function Invoke-WaitCase {
  param([string]$Name, [object[]]$States, [bool]$Online, [int]$Ticks)
  $script:FakeGatewayOnline = $Online
  $script:GatewayProbes = 0
  $script:Sleeps = 0
  $script:SleptMs = 0
  $script:Sequence = @($States)
  $script:Manager = [pscustomobject]@{ TetheringOperationalState = $script:Sequence[0] }
  $script:heatMgrs = @($script:Manager)
  $ok = [bool](Wait-HeatSettled $Ticks)
  $probesDuringWait = $script:GatewayProbes
  $final = [string](Get-HeatState)
  Write-Output ($Name + '|' + $ok + '|' + $script:Sleeps + '|' + $script:SleptMs + '|' + $final + '|' + $probesDuringWait)
}
# States[0] 是首次读取看到的值；每次 sleep 后推进一格，末项保持。
Invoke-WaitCase 'settled-on-immediate' @('On') $false 5
Invoke-WaitCase 'settled-off-immediate' @('Off') $false 5
Invoke-WaitCase 'blank-gateway-offline-is-settled' @($null) $false 5
Invoke-WaitCase 'blank-gateway-online-is-on' @($null) $true 5
Invoke-WaitCase 'transition-then-off' @('InTransition', 'InTransition', 'Off') $true 5
Invoke-WaitCase 'transition-then-on' @('InTransition', 'On') $true 5
Invoke-WaitCase 'unknown-then-off' @('Unknown', 'Off') $true 5
Invoke-WaitCase 'transition-never-settles' @('InTransition') $true 4
Invoke-WaitCase 'unknown-never-settles' @('Unknown') $true 3
Invoke-WaitCase 'future-state-never-settles' @('Paused') $true 2
Invoke-WaitCase 'zero-ticks-does-not-sleep' @('InTransition', 'Off') $false 0
`
	file := filepath.Join(t.TempDir(), "heat-settled.ps1")
	if err := os.WriteFile(file, append([]byte(utf8BOM), harness...), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(
		"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("settled wait harness failed: %v\n%s\n--- harness ---\n%s", err, output, harness)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n")
	type expectation struct {
		settled bool
		sleeps  int
		final   string
		probes  int // 只在 Wait-HeatSettled 期间统计；尾部的 Get-HeatState 不计入
	}
	want := map[string]expectation{
		"settled-on-immediate":             {true, 0, "On", 0},
		"settled-off-immediate":            {true, 0, "Off", 1},
		"blank-gateway-offline-is-settled": {true, 0, "", 1},
		"blank-gateway-online-is-on":       {true, 0, "On", 1},
		// 过渡态开始不查网关；落定 Off 后网关在线仍是热点活着的证据 → On。
		"transition-then-off": {true, 2, "On", 1},
		"transition-then-on":  {true, 1, "On", 0},
		"unknown-then-off":    {true, 1, "On", 1},
		// 关键回归：网关再亮也不能把过渡态/Unknown 改写成 On 或当成已关闭。
		"transition-never-settles": {false, 4, "InTransition", 0},
		"unknown-never-settles":    {false, 3, "Unknown", 0},
		// 不认识的未来状态同样未定，不猜、不查网关、不当作 Off。
		"future-state-never-settles": {false, 2, "Paused", 0},
		"zero-ticks-does-not-sleep":  {false, 0, "InTransition", 0},
	}
	if len(lines) != len(want) {
		t.Fatalf("expected %d settled wait results, got %d:\n%s", len(want), len(lines), output)
	}
	seen := 0
	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) != 6 {
			t.Fatalf("malformed settled wait result %q", line)
		}
		name, final := parts[0], parts[4]
		expected, ok := want[name]
		if !ok {
			t.Fatalf("unexpected settled wait case %q", name)
		}
		seen++
		gotSettled, settledErr := strconv.ParseBool(strings.ToLower(parts[1]))
		sleeps, sleepsErr := strconv.Atoi(parts[2])
		sleptMs, msErr := strconv.Atoi(parts[3])
		probes, probesErr := strconv.Atoi(parts[5])
		if settledErr != nil || sleepsErr != nil || msErr != nil || probesErr != nil {
			t.Fatalf("%s: malformed numeric result %q", name, line)
		}
		if gotSettled != expected.settled || sleeps != expected.sleeps || final != expected.final || probes != expected.probes {
			t.Errorf("%s: got settled=%t sleeps=%d final=%q probes=%d, want settled=%t sleeps=%d final=%q probes=%d",
				name, gotSettled, sleeps, final, probes, expected.settled, expected.sleeps, expected.final, expected.probes)
		}
		if sleptMs != sleeps*200 {
			t.Errorf("%s: waited %d ms over %d sleeps, want 200 ms per tick", name, sleptMs, sleeps)
		}
	}
	if seen != len(want) {
		t.Fatalf("expected %d settled wait cases, saw %d", len(want), seen)
	}
}
