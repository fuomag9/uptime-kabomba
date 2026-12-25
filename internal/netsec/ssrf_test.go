package netsec

import (
	"context"
	"testing"
)

func TestValidateIPBlocksMetadataEvenWhenAllowPrivateIPsTrue(t *testing.T) {
	ssrf := NewSSRFProtection(true, false)

	cases := []string{
		"169.254.169.254",
		"::ffff:169.254.169.254",
		"169.254.170.2",
		"fd00:ec2::254",
		"100.100.100.200",
		"metadata.google.internal",
		"metadata.google.internal.",
		"http://metadata.google.internal./computeMetadata/v1/",
	}

	for _, target := range cases {
		var err error
		if len(target) >= 7 && target[:7] == "http://" {
			err = ssrf.ValidateURL(target)
		} else {
			err = ssrf.ValidateHost(target)
		}
		if err == nil {
			t.Errorf("expected %q to be blocked when allowPrivateIPs=true and allowMetadataEndpoints=false", target)
		}
	}
}

func TestValidateIPBlocksPrivateAndReservedRanges(t *testing.T) {
	ssrf := NewSSRFProtection(false, false)

	blocked := []string{
		"127.0.0.1",
		"localhost",
		"localhost.",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"0.0.0.1",
		"100.64.0.1",
		"100.100.100.200",
		"192.0.0.1",
		"198.18.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::1",
		"[::1]",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"64:ff9b::169.254.169.254",
		"fc00::1",
		"fe80::1",
		"2002::1",
		"2001::1",
	}

	for _, host := range blocked {
		if err := ssrf.ValidateHost(host); err == nil {
			t.Errorf("expected %q to be blocked", host)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"2606:4700:4700::1111",
	}
	for _, host := range allowed {
		if err := ssrf.ValidateHost(host); err != nil {
			t.Errorf("expected %q to be allowed, got error: %v", host, err)
		}
	}
}

func TestResolveHostContextRespectsIPFamily(t *testing.T) {
	ssrf := NewSSRFProtection(false, false)
	ctx := context.Background()

	if _, err := ssrf.ResolveHostContext(ctx, "1.1.1.1", "tcp6"); err == nil {
		t.Error("expected IPv4 literal to fail when tcp6 is requested")
	}
	if _, err := ssrf.ResolveHostContext(ctx, "2606:4700:4700::1111", "tcp4"); err == nil {
		t.Error("expected IPv6 literal to fail when tcp4 is requested")
	}

	ip4, err := ssrf.ResolveHostContext(ctx, "1.1.1.1", "tcp4")
	if err != nil || ip4.String() != "1.1.1.1" {
		t.Fatalf("expected 1.1.1.1 for tcp4, got %v, err=%v", ip4, err)
	}
	ip6, err := ssrf.ResolveHostContext(ctx, "[2606:4700:4700::1111]", "tcp6")
	if err != nil || ip6.String() != "2606:4700:4700::1111" {
		t.Fatalf("expected 2606:4700:4700::1111 for tcp6, got %v, err=%v", ip6, err)
	}
}
