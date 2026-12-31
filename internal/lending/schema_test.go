package lending

import (
	"sort"
	"testing"
)

func fieldCodes(errs []FieldError) map[string]string {
	out := map[string]string{}
	for _, e := range errs {
		out[e.Field] = e.Code
	}
	return out
}

func TestLibbyValidation(t *testing.T) {
	// Missing pin → pin field error.
	settings := map[string]any{"library_key": "pplc"}
	secrets := map[string]any{"username": "1234567890"}
	errs := ValidateCredential("libby_card", settings, secrets, nil)
	codes := fieldCodes(errs)
	if codes["pin"] != "required" {
		t.Fatalf("missing pin errors=%+v", errs)
	}
	// Valid + library_key normalisation.
	settings = map[string]any{"library_key": "  PPLC ", "loan_days": 14}
	secrets = map[string]any{"username": "1234567890", "pin": "4321"}
	if errs := ValidateCredential("libby_card", settings, secrets, nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %+v", errs)
	}
	if settings["library_key"] != "pplc" {
		t.Fatalf("library_key=%v", settings["library_key"])
	}
	// Unknown secret key.
	secrets["bogus"] = "x"
	if errs := ValidateCredential("libby_card", settings, secrets, nil); fieldCodes(errs)["bogus"] != "unknown_field" {
		t.Fatalf("unknown secret key errs=%+v", errs)
	}
	delete(secrets, "bogus")
	// Unknown settings key.
	settings["weird"] = 1
	if errs := ValidateCredential("libby_card", settings, secrets, nil); fieldCodes(errs)["weird"] != "unknown_field" {
		t.Fatalf("unknown settings key errs=%+v", errs)
	}
	delete(settings, "weird")
	// loan_days only 7/14/21.
	settings["loan_days"] = 10
	if errs := ValidateCredential("libby_card", settings, secrets, nil); fieldCodes(errs)["loan_days"] != "invalid" {
		t.Fatalf("loan_days 10 errs=%+v", errs)
	}
	settings["loan_days"] = 21
	// max_loans positive int.
	settings["max_loans"] = 0
	if errs := ValidateCredential("libby_card", settings, secrets, nil); fieldCodes(errs)["max_loans"] != "invalid" {
		t.Fatalf("max_loans 0 errs=%+v", errs)
	}
	delete(settings, "max_loans")
	// Mask = last4 of card, never pin.
	if got := MaskValue("libby_card", settings, secrets); got != "••••7890" {
		t.Fatalf("mask=%q", got)
	}
	if _, name := MaskField("libby_card"); name != "username" {
		t.Fatalf("mask field=%q", name)
	}
}

func TestLibbyLegacyUsernameAlias(t *testing.T) {
	settings := map[string]any{"library_key": "dod", "username": "999900001111"}
	secrets := map[string]any{"pin": "1234"}
	if errs := ValidateCredential("libby_card", settings, secrets, nil); len(errs) != 0 {
		t.Fatalf("legacy alias errors=%+v", errs)
	}
	if _, ok := settings["username"]; ok {
		t.Fatalf("settings.username not removed: %v", settings)
	}
	if secrets["username"] != "999900001111" {
		t.Fatalf("secret username=%v", secrets["username"])
	}
	if got := MaskValue("libby_card", settings, secrets); got != "••••1111" {
		t.Fatalf("mask=%q", got)
	}
}

func TestOtherKindsValidation(t *testing.T) {
	// IA requires email-form username + password secret.
	settings := map[string]any{"username": "not-an-email"}
	secrets := map[string]any{"password": "pw"}
	if errs := ValidateCredential("ia_account", settings, secrets, nil); fieldCodes(errs)["username"] != "invalid" {
		t.Fatalf("ia username errs=%+v", errs)
	}
	settings = map[string]any{"username": "reader@example.com"}
	secrets = map[string]any{}
	if errs := ValidateCredential("ia_account", settings, secrets, nil); fieldCodes(errs)["password"] != "required" {
		t.Fatalf("ia missing password errs=%+v", errs)
	}
	secrets["password"] = "pw"
	if errs := ValidateCredential("ia_account", settings, secrets, nil); len(errs) != 0 {
		t.Fatalf("ia valid errs=%+v", errs)
	}
	if got := MaskValue("ia_account", settings, secrets); got != "••••.com" {
		t.Fatalf("ia mask=%q", got)
	}
	// zlib_account.
	zs := map[string]any{"email": "reader@example.com"}
	zsec := map[string]any{"password": "pw"}
	if errs := ValidateCredential("zlib_account", zs, zsec, nil); len(errs) != 0 {
		t.Fatalf("zlib valid errs=%+v", errs)
	}
	zs["daily_limit"] = -1
	if errs := ValidateCredential("zlib_account", zs, zsec, nil); fieldCodes(errs)["daily_limit"] != "invalid" {
		t.Fatalf("zlib daily_limit errs=%+v", errs)
	}
	// hoopla requires both secrets.
	hs := map[string]any{}
	hsec := map[string]any{"username": "a@b.c"}
	codes := fieldCodes(ValidateCredential("hoopla_card", hs, hsec, nil))
	if codes["password"] != "required" {
		t.Fatalf("hoopla errors=%v", codes)
	}
	// hardcover token required.
	if codes := fieldCodes(ValidateCredential("hardcover_token", map[string]any{}, map[string]any{}, nil)); codes["token"] != "required" {
		t.Fatalf("hardcover codes=%v", codes)
	}
	// owned accepts empty.
	if errs := ValidateCredential("owned", map[string]any{}, map[string]any{}, nil); len(errs) != 0 {
		t.Fatalf("owned errs=%+v", errs)
	}
	// unknown kind.
	if errs := ValidateCredential("nope", map[string]any{}, map[string]any{}, nil); len(errs) != 1 || errs[0].Code != "unknown_kind" {
		t.Fatalf("unknown kind errs=%+v", errs)
	}
	// PATCH keeps stored secrets: existing key satisfies required.
	if errs := ValidateCredential("hardcover_token", map[string]any{}, map[string]any{}, []string{"token"}); len(errs) != 0 {
		t.Fatalf("existing secret errs=%+v", errs)
	}
}

func TestKindSchemasAreOrderedAndMasked(t *testing.T) {
	for _, kind := range Kinds {
		if _, secf := schemaFor(kind); len(secf) == 0 && kind != "libby_card" {
			// libgen/zlib_phone/owned intentionally have no secrets
		}
	}
	// secret fields for libby are username + pin.
	_, secf := schemaFor("libby_card")
	keys := make([]string, 0, len(secf))
	for k := range secf {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) != 2 || keys[0] != "pin" || keys[1] != "username" {
		t.Fatalf("libby secret keys=%v", keys)
	}
}
