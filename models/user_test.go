package models

import "testing"

// The password minimum counts characters, not bytes: Cyrillic letters are
// two bytes each, so four of them are four characters, not eight.
func TestPasswordTooShortCountsCharactersNotBytes(t *testing.T) {
	cases := []struct {
		name     string
		password string
		tooShort bool
	}{
		{"empty", "", true},
		{"seven characters", "seven77", true},
		{"eight characters", "abcd1234", false},
		{"longer than eight", "long-enough-pass", false},
		{"six cyrillic letters, twelve bytes", "пароль", true},
		{"four cyrillic letters, eight bytes", "паро", true},
		{"eight characters with cyrillic letters", "пароль12", false},
		// Spaces are characters someone typed, not padding to strip.
		{"ten characters counting the spaces", "  abcdef  ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PasswordTooShort(tc.password); got != tc.tooShort {
				t.Errorf("PasswordTooShort(%q) = %v, want %v", tc.password, got, tc.tooShort)
			}
		})
	}
}

// CheckValues reports the first field that fails, as the code the answer
// carries, and checks the login before the address and the address before
// the password.
func TestRegisterRequestCheckValuesReportsTheFailingField(t *testing.T) {
	cases := []struct {
		name     string
		login    string
		email    string
		password string
		code     string
	}{
		{"valid", "newcomer", "newcomer@example.com", "long-enough-pass", ""},
		{"dotted login", "new.comer", "newcomer@example.com", "long-enough-pass", ""},
		{"login with underscore and hyphen", "new_comer-2", "newcomer@example.com", "long-enough-pass", ""},
		{"login of spaces only", "   ", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"cyrillic login", "читатель", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"login with a space", "new comer", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"login with an at sign", "new@comer", "newcomer@example.com", "long-enough-pass", "bad_username"},
		{"bad email", "newcomer", "not-an-email", "long-enough-pass", "bad_email"},
		{"email of spaces only", "newcomer", "   ", "long-enough-pass", "bad_email"},
		{"short password", "newcomer", "newcomer@example.com", "seven77", "bad_password"},
		{"password of four cyrillic letters", "newcomer", "newcomer@example.com", "паро", "bad_password"},
		{"login reported before the email", "читатель", "not-an-email", "long-enough-pass", "bad_username"},
		{"email reported before the password", "newcomer", "not-an-email", "seven77", "bad_email"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := RegisterRequest{Login: tc.login, Email: tc.email, Password: tc.password}
			if got := r.CheckValues(); got != tc.code {
				t.Errorf("CheckValues() = %q, want %q", got, tc.code)
			}
		})
	}
}

// What a person cannot see around their login and address is not part of
// them: CheckValues trims it, and the trimmed values are what gets stored.
func TestRegisterRequestCheckValuesTrimsLoginAndEmail(t *testing.T) {
	r := RegisterRequest{
		Login: "  newcomer  ", Email: " newcomer@example.com\t", Password: "long-enough-pass",
	}
	if code := r.CheckValues(); code != "" {
		t.Fatalf("CheckValues() = %q, want empty", code)
	}
	if r.Login != "newcomer" {
		t.Errorf("Login = %q, want %q", r.Login, "newcomer")
	}
	if r.Email != "newcomer@example.com" {
		t.Errorf("Email = %q, want %q", r.Email, "newcomer@example.com")
	}
}

// The password is never trimmed: its spaces are characters someone chose.
// Ten characters with spaces around six letters fall under the minimum once
// trimmed, so this also proves the length check sees the password as typed.
func TestRegisterRequestCheckValuesDoesNotTrimThePassword(t *testing.T) {
	r := RegisterRequest{
		Login: "newcomer", Email: "newcomer@example.com", Password: "  abcdef  ",
	}
	if code := r.CheckValues(); code != "" {
		t.Fatalf("CheckValues() = %q, want empty", code)
	}
	if r.Password != "  abcdef  " {
		t.Errorf("Password = %q, want %q", r.Password, "  abcdef  ")
	}
}
