package pki

import (
	"crypto/x509"
	"testing"
	"time"
)

func TestClampNotAfter(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	requested := now.Add(365 * 24 * time.Hour)
	issuer := now.Add(10 * 24 * time.Hour)

	if got := ClampNotAfter(requested, issuer); !got.Equal(issuer) {
		t.Fatalf("ClampNotAfter(requested, issuer) = %s, want issuer expiry %s", got, issuer)
	}
	if got := ClampNotAfter(issuer, requested); !got.Equal(issuer) {
		t.Fatalf("ClampNotAfter(within CA expiry) = %s, want %s", got, issuer)
	}
	if got := ClampNotAfter(issuer, issuer); !got.Equal(issuer) {
		t.Fatalf("ClampNotAfter(equal) = %s, want %s", got, issuer)
	}
}

func TestAssessRenewal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	warnBefore := 30 * 24 * time.Hour
	validity := 365 * 24 * time.Hour
	shortCA := &x509.Certificate{NotAfter: now.Add(10 * 24 * time.Hour)}
	longCA := &x509.Certificate{NotAfter: now.Add(10 * 365 * 24 * time.Hour)}

	tests := []struct {
		name           string
		cert           *x509.Certificate
		issuer         *x509.Certificate
		wantNeeded     bool
		wantExpiryOnly bool
	}{
		{
			name:           "CA 剩余 10 天且叶子已到上限：终态不续期",
			cert:           &x509.Certificate{NotAfter: shortCA.NotAfter},
			issuer:         shortCA,
			wantNeeded:     false,
			wantExpiryOnly: true,
		},
		{
			name:       "CA 仍可延长：叶子虽在窗口内仍应续期",
			cert:       &x509.Certificate{NotAfter: now.Add(5 * 24 * time.Hour)},
			issuer:     shortCA,
			wantNeeded: true,
		},
		{
			name:       "CA 有效期长：普通续期窗口照常续期",
			cert:       &x509.Certificate{NotAfter: now.Add(5 * 24 * time.Hour)},
			issuer:     longCA,
			wantNeeded: true,
		},
		{
			name:       "未进入窗口且 CA 有效期长：不续期",
			cert:       &x509.Certificate{NotAfter: now.Add(60 * 24 * time.Hour)},
			issuer:     longCA,
			wantNeeded: false,
		},
		{
			name:       "已过期即使到上限也必须尝试续期（由签发报错）",
			cert:       &x509.Certificate{NotAfter: now.Add(-time.Hour)},
			issuer:     shortCA,
			wantNeeded: true,
		},
		{
			name:       "未知签发者：退化为固定续期窗口",
			cert:       &x509.Certificate{NotAfter: now.Add(5 * 24 * time.Hour)},
			issuer:     nil,
			wantNeeded: true,
		},
		{
			name:       "nil 证书",
			cert:       nil,
			issuer:     longCA,
			wantNeeded: true,
		},
		{
			name:       "叶子超出 CA 到期上限：重签钳回上限",
			cert:       &x509.Certificate{NotAfter: shortCA.NotAfter.Add(24 * time.Hour)},
			issuer:     shortCA,
			wantNeeded: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AssessRenewal(tt.cert, tt.issuer, validity, warnBefore, now)
			if got.Needed != tt.wantNeeded {
				t.Fatalf("Needed = %v, want %v (decision=%+v)", got.Needed, tt.wantNeeded, got)
			}
			if got.CAExpiryLimited != tt.wantExpiryOnly {
				t.Fatalf("CAExpiryLimited = %v, want %v (decision=%+v)", got.CAExpiryLimited, tt.wantExpiryOnly, got)
			}
			if NeedsRenewal(tt.cert, tt.issuer, validity, warnBefore, now) != got.Needed {
				t.Fatal("NeedsRenewal 与 AssessRenewal 的判定不一致")
			}
		})
	}
}
