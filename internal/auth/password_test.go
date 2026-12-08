package auth

import "testing"

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(hash, "correct horse battery") {
		t.Fatal("valid password rejected")
	}
	if VerifyPassword(hash, "wrong password") {
		t.Fatal("wrong password accepted")
	}
	if VerifyPassword("not-a-hash", "anything") {
		t.Fatal("malformed hash accepted")
	}
}

func TestNewToken(t *testing.T) {
	token, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 {
		t.Fatalf("token too short: %d", len(token))
	}
	again, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if token == again {
		t.Fatal("tokens repeated")
	}
	if TokenHash(token) == token {
		t.Fatal("token hash should differ from token")
	}
}

func TestValidateCredentials(t *testing.T) {
	if err := ValidatePassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
	if err := ValidatePassword("long enough"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateUsername("  "); err == nil {
		t.Fatal("blank username accepted")
	}
	if err := ValidateUsername("admin"); err != nil {
		t.Fatal(err)
	}
}
