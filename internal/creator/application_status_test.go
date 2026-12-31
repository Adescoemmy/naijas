package creator

import "testing"

func TestApplicationStatusFor(t *testing.T) {
	cases := []struct {
		in           string
		wantStatus   string
		wantResubmit bool
		wantStudio   bool
	}{
		{"none", "none", true, false},
		{"", "none", true, false},
		{KYCPending, KYCPending, false, false},
		{KYCUnderReview, KYCUnderReview, false, false},
		{KYCApproved, KYCApproved, false, true},
		{KYCRejected, KYCRejected, true, false},
	}
	for _, c := range cases {
		got := ApplicationStatusFor(c.in)
		if got.Status != c.wantStatus || got.CanResubmit != c.wantResubmit || got.CanAccessStudio != c.wantStudio {
			t.Errorf("ApplicationStatusFor(%q) = %+v", c.in, got)
		}
		if len(got.NextSteps) == 0 {
			t.Errorf("ApplicationStatusFor(%q) has no next steps", c.in)
		}
	}
}
