package selector

import "testing"

func TestMatchPattern(t *testing.T) {
	tests := []struct {
		pattern string
		value   string
		want    bool
		wild    bool
		wantErr bool
	}{
		{"aws_s3_bucket", "aws_s3_bucket", true, false, false},
		{"aws_s3_bucket", "aws_instance", false, false, false},
		{"*", "anything", true, true, false},
		{"*", "", true, true, false},
		{"aws_*", "aws_s3_bucket", true, true, false},
		{"aws_*", "google_storage_bucket", false, true, false},
		{"web_?", "web_1", true, true, false},
		{"web_?", "web_12", false, true, false},
		{"terraform-aws-modules/*/aws", "terraform-aws-modules/vpc/aws", true, true, false},
		{"/^aws_(s3|ec2)_/", "aws_s3_bucket", true, true, false},
		{"/^aws_(s3|ec2)_/", "aws_rds_cluster", false, true, false},
		{"/[invalid/", "foo", false, true, true},
	}

	for _, tc := range tests {
		if got := IsWildcard(tc.pattern); got != tc.wild {
			t.Errorf("IsWildcard(%q) = %v, want %v", tc.pattern, got, tc.wild)
		}
		got, err := MatchPattern(tc.pattern, tc.value)
		if (err != nil) != tc.wantErr {
			t.Errorf("MatchPattern(%q, %q) err = %v, wantErr %v", tc.pattern, tc.value, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("MatchPattern(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

func TestSpecMatch(t *testing.T) {
	spec := Spec{Type: "resource", Labels: []string{"aws_s3_*", "logs"}}
	if !spec.IsWildcard() {
		t.Fatalf("expected wildcard spec")
	}
	ok, err := spec.Match("resource", []string{"aws_s3_bucket", "logs"})
	if err != nil || !ok {
		t.Fatalf("expected match, got ok=%v err=%v", ok, err)
	}
	ok, err = spec.Match("resource", []string{"aws_s3_bucket"})
	if err != nil || ok {
		t.Fatalf("expected label-count mismatch to return false, got ok=%v err=%v", ok, err)
	}

	exact := Spec{Type: "terraform"}
	if exact.IsWildcard() {
		t.Fatalf("expected non-wildcard spec")
	}
	if ok, _ := exact.Match("terraform", nil); !ok {
		t.Fatalf("expected 0-label block match")
	}
}
