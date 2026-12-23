package auth

import (
	"strings"
	"testing"
)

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

func TestWeakPasswordParams(t *testing.T) {
	hash, err := HashPasswordWithParams("correct horse battery", WeakParams)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hash, "m=16384,t=3,p=1") {
		t.Fatalf("weak hash = %s", hash)
	}
	if !VerifyPassword(hash, "correct horse battery") {
		t.Fatal("weak hash rejected")
	}
	params, err := ParseParams(hash)
	if err != nil {
		t.Fatal(err)
	}
	if params.Memory != 16*1024 || params.Time != 3 || params.Threads != 1 {
		t.Fatalf("parsed params = %+v", params)
	}
	if memory, ok := HashMemory(hash); !ok || memory != 16*1024 {
		t.Fatalf("hash memory = %d ok=%v", memory, ok)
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
	if err := ValidatePassword(""); err == nil {
		t.Fatal("empty password accepted")
	}
	if err := ValidatePassword("a"); err != nil {
		t.Fatal(err)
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
