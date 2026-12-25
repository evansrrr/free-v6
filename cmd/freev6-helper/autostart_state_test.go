package main

import (
	"encoding/binary"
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
