// winres writes the resources of the Windows program: the manifest, which asks
// for the current look of windows, and the version, which Windows shows in the
// properties of the file and when it asks for the rights of an administrator.
//
//	go run ./cmd/nas-agent/winres VERSION cmd/nas-agent/rsrc_windows_amd64.syso
//
// The Go linker takes the file along when it lies beside the source.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"unicode/utf16"
)

const manifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity type="win32" name="Wolfnet.NASBackup" version="1.0.0.0" processorArchitecture="amd64"/>
  <dependency><dependentAssembly>
    <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
  </dependentAssembly></dependency>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3"><security><requestedPrivileges>
    <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
  </requestedPrivileges></security></trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1"><application>
    <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
  </application></compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings>
    <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
    <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2, PerMonitor</dpiAwareness>
    <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
  </windowsSettings></application>
</assembly>
`

const lang, codepage = 0x0404, 1200 // Chinese (Taiwan), Unicode

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: winres VERSION FILE")
		os.Exit(2)
	}
	if err := os.WriteFile(os.Args[2], object(section([]resource{{16, 1, lang, versionInfo(os.Args[1])}, {24, 1, 0x409, []byte(manifest)}})), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type resource struct {
	kind, id, lang uint32 // 16: version, 24: manifest. In this order
	data           []byte
}

func put(b *bytes.Buffer, v ...any) {
	for _, x := range v {
		binary.Write(b, binary.LittleEndian, x)
	}
}

func pad(b *bytes.Buffer, n int) {
	for b.Len()%n != 0 {
		b.WriteByte(0)
	}
}

// section is the tree of resources: kind, id, language, then the data. fix
// lists where the linker has to put addresses.
func section(l []resource) (raw []byte, fix []uint32) {
	n := uint32(len(l))
	dir := func(b *bytes.Buffer, entries uint32) {
		put(b, uint32(0), uint32(0), uint16(0), uint16(0), uint16(0), uint16(entries))
	}
	const sub = 1 << 31 // the entry leads to another directory
	ids := 16 + 8*n
	langs := ids + 24*n
	entries := langs + 24*n
	at := entries + 16*n
	var b, data bytes.Buffer
	dir(&b, n)
	for i, r := range l {
		put(&b, r.kind, sub|ids+24*uint32(i))
	}
	for i, r := range l {
		dir(&b, 1)
		put(&b, r.id, sub|langs+24*uint32(i))
	}
	for i, r := range l {
		dir(&b, 1)
		put(&b, r.lang, entries+16*uint32(i))
	}
	for _, r := range l {
		fix = append(fix, uint32(b.Len()))
		put(&b, at+uint32(data.Len()), uint32(len(r.data)), uint32(0), uint32(0))
		data.Write(r.data)
		pad(&data, 8)
	}
	return append(b.Bytes(), data.Bytes()...), fix
}

// object is a COFF file with this one section.
func object(raw []byte, fix []uint32) []byte {
	const header = 20 + 40
	var b bytes.Buffer
	relocs := uint32(header + len(raw))
	symbols := relocs + 10*uint32(len(fix))
	put(&b, uint16(0x8664), uint16(1), uint32(0), symbols, uint32(1), uint16(0), uint16(0))
	put(&b, [8]byte{'.', 'r', 's', 'r', 'c'}, uint32(0), uint32(0), uint32(len(raw)), uint32(header), relocs, uint32(0), uint16(len(fix)), uint16(0), uint32(0x40000040)) // data, readable
	b.Write(raw)
	for _, f := range fix {
		put(&b, f, uint32(0), uint16(3)) // IMAGE_REL_AMD64_ADDR32NB
	}
	put(&b, [8]byte{'.', 'r', 's', 'r', 'c'}, uint32(0), uint16(1), uint16(0), uint8(3), uint8(0))
	put(&b, uint32(4)) // no strings
	return b.Bytes()
}

func versionInfo(v string) []byte {
	var n [3]uint16
	fmt.Sscanf(v, "%d.%d.%d", &n[0], &n[1], &n[2])
	var fixed bytes.Buffer
	hi, lo := uint32(n[0])<<16|uint32(n[1]), uint32(n[2])<<16
	put(&fixed, uint32(0xFEEF04BD), uint32(0x10000), hi, lo, hi, lo, uint32(0x3f), uint32(0), uint32(0x40004), uint32(1), uint32(0), uint32(0), uint32(0))
	var words [][]byte
	for _, x := range [][2]string{{"CompanyName", "Wolfnet NAS"}, {"FileDescription", "NAS 備份"}, {"FileVersion", v}, {"InternalName", "nas-agent"}, {"OriginalFilename", "nas-agent.exe"}, {"ProductName", "Wolfnet NAS"}, {"ProductVersion", v}} {
		u := utf16.Encode([]rune(x[1] + "\x00"))
		var t bytes.Buffer
		put(&t, u)
		words = append(words, block(x[0], 1, len(u), t.Bytes()))
	}
	var tr bytes.Buffer
	put(&tr, uint16(lang), uint16(codepage))
	return block("VS_VERSION_INFO", 0, fixed.Len(), fixed.Bytes(),
		block("StringFileInfo", 1, 0, nil, block(fmt.Sprintf("%04X%04X", lang, codepage), 1, 0, nil, words...)),
		block("VarFileInfo", 1, 0, nil, block("Translation", 0, tr.Len(), tr.Bytes())))
}

// block is one part of the version: a name, a value and more parts.
func block(name string, text uint16, size int, value []byte, parts ...[]byte) []byte {
	var b bytes.Buffer
	put(&b, uint16(0), uint16(size), text, utf16.Encode([]rune(name+"\x00")))
	pad(&b, 4)
	b.Write(value)
	for _, p := range parts {
		pad(&b, 4)
		b.Write(p)
	}
	r := b.Bytes()
	binary.LittleEndian.PutUint16(r, uint16(len(r)))
	return r
}
