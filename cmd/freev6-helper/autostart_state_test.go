package main

import (
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
)

func encodeTaskUTF16(document string) []byte {
	units := utf16.Encode([]rune(document))
	data := make([]byte, 2+len(units)*2)
	data[0], data[1] = 0xFF, 0xFE
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[2+i*2:], unit)
	}
	return data
}

func TestTaskDefinitionMatchesCurrentInstall(t *testing.T) {
	exe := `D:\app\FreeV6\freev6-desktop.exe`
	definition := autostartTaskXML(exe, `PC\user`)
	if !taskDefinitionMatches(definition, exe) {
		t.Fatal("fresh task XML must match the install it was rendered for")
	}
	// Windows paths are case-insensitive and Task Scheduler may normalize case.
	if !taskDefinitionMatches(definition, `d:\APP\freev6\FREEV6-DESKTOP.EXE`) {
		t.Fatal("command match should be case-insensitive")
	}
	if taskDefinitionMatches(definition, `D:\other\freev6-desktop.exe`) {
		t.Fatal("different install dir must not match")
	}
	if taskDefinitionMatches(`<Task><Actions><Exec><Command>D:\app\FreeV6\freev6-desktop.exe</Command></Exec></Actions></Task>`, exe) {
		t.Fatal("missing logon trigger/arguments must fall back to a rewrite")
	}
}

// 存在但被禁用的任务/登录触发器不能再走「已是最新」快路径；缺省 Enabled
// （schema 默认 true）仍应命中。
func TestTaskDefinitionMatchesRespectsEnabledStates(t *testing.T) {
	exe := `D:\app\FreeV6\freev6-desktop.exe`
	base := autostartTaskXML(exe, `PC\user`)
	if !taskDefinitionMatches(base, exe) {
		t.Fatal("default task with absent Enabled fields must match")
	}

	disabledTask := strings.Replace(base, "<Settings>", "<Settings>\n    <Enabled>false</Enabled>", 1)
	if disabledTask == base || taskDefinitionMatches(disabledTask, exe) {
		t.Fatal("disabled task (Settings/Enabled=false) must not take the fast path")
	}
	disabledTrigger := strings.Replace(base, "<LogonTrigger>\n      <Enabled>true</Enabled>", "<LogonTrigger>\n      <Enabled>false</Enabled>", 1)
	if disabledTrigger == base || taskDefinitionMatches(disabledTrigger, exe) {
		t.Fatal("disabled logon trigger must not take the fast path")
	}
	explicitTrue := strings.Replace(base, "<Settings>", "<Settings>\n    <Enabled>true</Enabled>", 1)
	if explicitTrue == base || !taskDefinitionMatches(explicitTrue, exe) {
		t.Fatal("explicit Enabled=true task should still match")
	}
}

func TestTaskDefinitionMatchesEscapesXML(t *testing.T) {
	exe := `D:\A & B\freev6-desktop.exe`
	definition := autostartTaskXML(exe, `PC\user`)
	if !taskDefinitionMatches(definition, exe) {
		t.Fatal("XML-escaped install path should match")
	}
}

func TestDecodeTaskFileHandlesUTF16AndPlainText(t *testing.T) {
	document := `<Task><Triggers><LogonTrigger/></Triggers></Task>`
	if got := decodeTaskFile(encodeTaskUTF16(document)); got != document {
		t.Fatalf("UTF-16 task file decoded to %q, want %q", got, document)
	}
	if got := decodeTaskFile([]byte(document)); got != document {
		t.Fatalf("plain task file decoded to %q, want %q", got, document)
	}
	if got := decodeTaskFile(nil); got != "" {
		t.Fatalf("empty task file must decode to empty string, got %q", got)
	}
}
