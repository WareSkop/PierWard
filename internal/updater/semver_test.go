package updater

import "testing"

func TestParseCompareAndSelectSemVer(t *testing.T) {
	v1, ok := ParseSemVer("v1.18.0")
	if !ok || v1.Major != 1 || v1.Minor != 18 || v1.Patch != 0 || !v1.PrefixV {
		t.Fatalf("unexpected ParseSemVer(v1.18.0): %+v ok=%v", v1, ok)
	}
	vPre, ok := ParseSemVer("1.18.1-rc1+build42")
	if !ok || vPre.Patch != 1 || vPre.Prerelease != "rc1" {
		t.Fatalf("unexpected ParseSemVer(prerelease): %+v ok=%v", vPre, ok)
	}
	if _, ok := ParseSemVer("latest"); ok {
		t.Fatal("expected latest not to parse as SemVer")
	}
	if _, ok := ParseSemVer("1.2"); ok {
		t.Fatal("expected 1.2 not to parse as 3-part SemVer")
	}

	vRel, _ := ParseSemVer("1.18.1")
	if CompareSemVer(vPre, vRel) >= 0 {
		t.Fatal("expected prerelease < stable release")
	}
	if CompareSemVer(vRel, v1) <= 0 {
		t.Fatal("expected 1.18.1 > v1.18.0")
	}

	tags := []string{"latest", "v1.18.0", "v1.18.2", "v1.18.5-beta1", "v1.19.1", "v2.0.0"}
	if got := SelectNextTag("v1.18.0", tags, "same_tag", false); got != "v1.18.0" {
		t.Fatalf("same_tag got %q", got)
	}
	if got := SelectNextTag("v1.18.0", tags, "semver_patch", false); got != "v1.18.2" {
		t.Fatalf("semver_patch (no prerelease) got %q, want v1.18.2", got)
	}
	if got := SelectNextTag("v1.18.0", tags, "semver_patch", true); got != "v1.18.5-beta1" {
		t.Fatalf("semver_patch (allow prerelease) got %q, want v1.18.5-beta1", got)
	}
	if got := SelectNextTag("v1.18.0", tags, "semver_minor", false); got != "v1.19.1" {
		t.Fatalf("semver_minor got %q, want v1.19.1", got)
	}
	if got := SelectNextTag("latest", tags, "semver_minor", false); got != "latest" {
		t.Fatalf("non-semver tag should stay unchanged, got %q", got)
	}
}
