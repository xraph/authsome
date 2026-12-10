package user_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/xraph/authsome/user"
)

func TestCanonicalEmail(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain address is only normalized", "  James@Example.com ", "james@example.com"},
		{"plus tag is dropped", "james+1@example.com", "james@example.com"},
		{"everything after the first plus is dropped", "james+a+b@example.com", "james@example.com"},
		{"dots are kept outside gmail", "j.ames@example.com", "j.ames@example.com"},
		{"gmail ignores dots", "J.Ames@Gmail.com", "james@gmail.com"},
		{"gmail dots and tag together", "j.a.mes+hello@gmail.com", "james@gmail.com"},
		{"googlemail is gmail", "james@googlemail.com", "james@gmail.com"},
		{"a leading plus leaves the address alone", "+james@example.com", "+james@example.com"},
		{"not an address is only normalized", " Not-An-Email ", "not-an-email"},
		{"empty stays empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, user.CanonicalEmail(tc.in))
		})
	}
}
