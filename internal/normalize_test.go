package internal

import "testing"

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"hermes":            "hermes",
		"Cert Manager":      "cert-manager",
		"cert-manager":      "cert-manager",
		"Cert_Manager":      "cert-manager",
		"  OpenShift 4.18 ": "openshift-4-18",
		"sacct/UNLIMITED!":  "sacct-unlimited",
		"---":               "",
		"":                  "",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestArtifactID(t *testing.T) {
	a := ArtifactID("/etc/pki/tls/certs/web.pem")
	b := ArtifactID("/etc/pki/tls/certs/web.pem")
	c := ArtifactID("/etc/pki/tls/certs/other.pem")
	if a != b || !hasPrefix(a, "Artifact/") || a == c {
		t.Fatalf("artifact id not deterministic/distinct: %q %q %q", a, b, c)
	}
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }
