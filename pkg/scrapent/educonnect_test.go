package scrapent

import "testing"

func TestFindEduConnectURL(t *testing.T) {
	// Shape of the minified WAYF bundle served by entcore.
	js := `Yc="https://educonnect.education.gouv.fr/idp/profile/SAML2/Unsolicited/SSO?providerId=urn%3Afi%3Aent%3Aprod-reims-1d-edu%3A1.0",` +
		`Bi="https://extranet.ac-reims.fr/sso/SSO?x=1",` +
		`Qc={providers:[{i18n:"wayf.student",acs:"/auth/login"},{i18n:"wayf.relative",acs:Yc},` +
		`{i18n:"wayf.perseducnat",children:[{i18n:"a",acs:Bi}]}],partners:[{logo:"/x.png"}]},` +
		`Zc={providers:[{i18n:"wayf.relative",acs:"https://educonnect.education.gouv.fr/other"}]},` +
		`sl={"wayf-v2":{"ent-ecoles.ac-reims.fr":Qc,"ent1d.ac-reunion.fr":Zc,"nope.fr":Xx}},Xx={providers:[{acs:"/auth/login"}]}`

	tests := []struct {
		domain, want string
		wantErr      bool
	}{
		{"ent-ecoles.ac-reims.fr", "https://educonnect.education.gouv.fr/idp/profile/SAML2/Unsolicited/SSO?providerId=urn%3Afi%3Aent%3Aprod-reims-1d-edu%3A1.0", false},
		{"ent1d.ac-reunion.fr", "https://educonnect.education.gouv.fr/other", false},
		{"nope.fr", "", true},
		{"unknown.fr", "", true},
	}
	for _, tt := range tests {
		got, err := findEduConnectURL(js, tt.domain)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("findEduConnectURL(%q) = %q, %v; want %q (err %v)", tt.domain, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestBalancedBraces(t *testing.T) {
	if got := balancedBraces(`{a:{b:"}"}},c={}`); got != `{a:{b:"}"}}` {
		t.Errorf("got %q", got)
	}
}
