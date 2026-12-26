package gateway

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
)

func encodeDNSName(name string) []byte {
	var buf bytes.Buffer
	for _, label := range bytes.Split([]byte(name), []byte(".")) {
		if len(label) == 0 {
			continue
		}
		buf.WriteByte(byte(len(label)))
		buf.Write(label)
	}
	buf.WriteByte(0)
	return buf.Bytes()
}

func TestParseMDNSResponse_ExtractsFriendlyNameAndModel(t *testing.T) {
	var pkt bytes.Buffer
	// Header: 0 questions, 2 answers, 0 ns, 0 ar
	pkt.Write([]byte{0, 0, 0x84, 0, 0, 0, 0, 2, 0, 0, 0, 0})
	// Answer 1: PTR _airplay._tcp.local -> Living-Display._airplay._tcp.local
	pkt.Write(encodeDNSName("_airplay._tcp.local"))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(12))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(1))
	_ = binary.Write(&pkt, binary.BigEndian, uint32(120))
	ptrData := encodeDNSName("Demo-Display\r\n._airplay._tcp.local")
	_ = binary.Write(&pkt, binary.BigEndian, uint16(len(ptrData)))
	pkt.Write(ptrData)
	// Answer 2: TXT model=AppleTV14,1 fn=Media-Box
	pkt.Write(encodeDNSName("Demo-Display._airplay._tcp.local"))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(16))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(1))
	_ = binary.Write(&pkt, binary.BigEndian, uint32(120))
	t1 := "model=AppleTV14,1"
	t2 := "fn=Media-Box\x00"
	_ = binary.Write(&pkt, binary.BigEndian, uint16(1+len(t1)+1+len(t2)))
	pkt.WriteByte(byte(len(t1)))
	pkt.WriteString(t1)
	pkt.WriteByte(byte(len(t2)))
	pkt.WriteString(t2)

	h := parseMDNSResponse(pkt.Bytes(), "192.0.2.50")
	if h.Name != "Media-Box" || h.Model != "AppleTV14,1" {
		t.Fatalf("unexpected mDNS hint: %+v", h)
	}
}

func TestSSDPParsingAndSSRFValidation(t *testing.T) {
	_, lanNet, _ := net.ParseCIDR("192.0.2.0/24")
	if !isSafeSSDPLocation("http://192.0.2.40:8080/desc.xml", "192.0.2.40", lanNet) {
		t.Fatal("expected matching LAN location to be allowed")
	}
	if isSafeSSDPLocation("http://198.51.100.1:80/desc.xml", "192.0.2.40", lanNet) {
		t.Fatal("mismatched/external location must be rejected")
	}
	if isSafeSSDPLocation("http://127.0.0.1:8080/admin", "127.0.0.1", lanNet) {
		t.Fatal("loopback location must be rejected")
	}
	if isSafeSSDPLocation("file:///etc/passwd", "192.0.2.40", lanNet) {
		t.Fatal("non-http scheme must be rejected")
	}
	xmlBody := []byte(`<root><device><friendlyName>Lab Speaker` + "\r\n" + `</friendlyName><manufacturer>Acme</manufacturer><modelName>S100</modelName></device></root>`)
	h, ok := parseSSDPXML(xmlBody)
	if !ok || h.Name != "Lab Speaker" || h.Vendor != "Acme" || h.Model != "S100" {
		t.Fatalf("unexpected SSDP XML hint: %+v ok=%v", h, ok)
	}
}

func TestParseNBSTATResponse(t *testing.T) {
	var pkt bytes.Buffer
	pkt.Write([]byte{0x80, 0x94, 0x84, 0x00, 0, 0, 0, 1, 0, 0, 0, 0})
	pkt.Write(encodeDNSName("CKAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(0x0021))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(0x0001))
	_ = binary.Write(&pkt, binary.BigEndian, uint32(0))
	_ = binary.Write(&pkt, binary.BigEndian, uint16(1+36))
	pkt.WriteByte(2)
	// First entry: group name (0x8000 set) -> skip
	pkt.Write([]byte("WORKGROUP      "))
	pkt.WriteByte(0x00)
	_ = binary.Write(&pkt, binary.BigEndian, uint16(0x8000))
	// Second entry: unique workstation <00>
	pkt.Write([]byte("LAB-MEDIA-PC   "))
	pkt.WriteByte(0x00)
	_ = binary.Write(&pkt, binary.BigEndian, uint16(0x0400))

	if got := parseNBSTATResponse(pkt.Bytes()); got != "LAB-MEDIA-PC" {
		t.Fatalf("parseNBSTATResponse = %q, want LAB-MEDIA-PC", got)
	}
}
