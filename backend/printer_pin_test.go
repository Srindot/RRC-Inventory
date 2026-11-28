package main

import (
	"strings"
	"testing"
	"time"
)

// The stand-in printers in these tests use a throwaway certificate named
// "mock-printer", so the certificate pin is off for them. The tests below
// switch it on to check the pin itself.
func init() {
	pinPrinterCerts = false
}

func withCertPin(t *testing.T) {
	t.Helper()
	pinPrinterCerts = true
	t.Cleanup(func() { pinPrinterCerts = false })
}

func TestVerifyPrinterCert(t *testing.T) {
	cert := selfSignedCert(t) // CN "mock-printer"

	if err := verifyPrinterCert(cert.Certificate, "mock-printer"); err != nil {
		t.Errorf("certificate for the right serial refused: %v", err)
	}
	if err := verifyPrinterCert(cert.Certificate, "MOCK-PRINTER"); err != nil {
		t.Errorf("serial case should not matter: %v", err)
	}
	err := verifyPrinterCert(cert.Certificate, "01P00A411600279")
	if err == nil || !strings.Contains(err.Error(), "mock-printer") {
		t.Errorf("certificate for another device accepted, or unclear error: %v", err)
	}
	if err := verifyPrinterCert(nil, "01P00A411600279"); err == nil {
		t.Error("no certificate at all was accepted")
	}
}

// End to end over a real TLS handshake: the status connection to a device
// whose certificate names a different serial never gets as far as sending the
// access code.
func TestStatusConnectionRefusesWrongCertificate(t *testing.T) {
	withCertPin(t)

	fake := newFakePrinterMQTT(t, "SERIAL1", "code1234")
	p := &printer{
		cfg:         PrinterConfig{ID: "p1", Name: "p1", Host: "127.0.0.1", Serial: "SERIAL1", AccessCode: "code1234"},
		mqttPort:    fake.port(),
		restart:     make(chan struct{}, 1),
		quit:        make(chan struct{}),
		statusRetry: 50 * time.Millisecond,
	}
	go p.runStatus()
	defer close(p.quit)

	time.Sleep(500 * time.Millisecond)
	if tried := fake.tried(); len(tried) != 0 {
		t.Fatalf("the access code was sent to a device with the wrong certificate: %v", tried)
	}
}

// And with the serial the certificate names, the same printer connects.
func TestStatusConnectionAcceptsMatchingCertificate(t *testing.T) {
	withCertPin(t)

	fake := newFakePrinterMQTT(t, "mock-printer", "code1234")
	p := &printer{
		cfg:         PrinterConfig{ID: "p1", Name: "p1", Host: "127.0.0.1", Serial: "mock-printer", AccessCode: "code1234"},
		mqttPort:    fake.port(),
		restart:     make(chan struct{}, 1),
		quit:        make(chan struct{}),
		statusRetry: 50 * time.Millisecond,
	}
	go p.runStatus()
	defer close(p.quit)

	waitFor(t, 5*time.Second, "a connection with the pin on", func() bool { return fake.acceptedCount() > 0 })
}

func TestPrinterTLSConfigChecksTheSerial(t *testing.T) {
	withCertPin(t)
	cfg := printerTLSConfig("SERIAL1")
	if !cfg.InsecureSkipVerify || cfg.VerifyPeerCertificate == nil {
		t.Fatal("expected chain verification off and the CN check on")
	}
	cert := selfSignedCert(t)
	if err := cfg.VerifyPeerCertificate(cert.Certificate, nil); err == nil {
		t.Error("mismatched CN accepted")
	}
}

func TestMQTTClientIDIsUniqueAndShort(t *testing.T) {
	id := mqttClientID("printer-1")
	if len(id) > 23 {
		t.Errorf("client id %q is longer than 23 characters", id)
	}
	if !strings.Contains(id, mqttClientSuffix) {
		t.Errorf("client id %q lacks the per-process suffix", id)
	}
	if long := mqttClientID("a-very-long-printer-name-indeed"); len(long) > 23 {
		t.Errorf("long id not trimmed: %q", long)
	}
}

func TestDuplicatePrinterIDsAreSkipped(t *testing.T) {
	configs, err := parsePrinterConfig("Printer 1|10.0.0.1|S1|c1,printer-1|10.0.0.2|S2|c2,Printer 2|10.0.0.3|S3|c3")
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 2 || configs[0].Serial != "S1" || configs[1].Serial != "S3" {
		t.Errorf("expected the duplicate id to be dropped, got %+v", configs)
	}
}
