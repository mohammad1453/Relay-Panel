package core

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Passwords are stored as Argon2id hashes in the standard "PHC" text form,
// the same form the Python version of Relay used, so imported passwords work.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 2
	argonKeyLen  = 32
)

// HashPassword returns a hash to store. Resellers may use any password
// (they asked for easy ones); it only has to be there and not absurdly long.
func HashPassword(password string) (string, error) {
	if n := len([]rune(password)); n < 1 || n > 256 {
		return "", Err("password_policy")
	}
	return hash(password), nil
}

// HashAdminPassword is HashPassword for the admin, whose account controls
// everything: at least 12 characters.
func HashAdminPassword(password string) (string, error) {
	if n := len([]rune(password)); n < 12 || n > 256 {
		return "", Err("admin_password_policy")
	}
	return hash(password), nil
}

func hash(password string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key))
}

// dummyHash is checked when a username does not exist, so the answer takes
// as long as for a real user.
var dummyHash, _ = HashPassword("not-a-real-password-" + randomCode(8))

// CheckPassword reports whether password matches the stored hash.
func CheckPassword(hash, password string) bool {
	if len(password) > 1024 {
		return false
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != 19 {
		return false
	}
	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return false
	}
	if memory > 1<<20 || time > 20 || threads == 0 {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 || len(want) > 128 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, time, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func randomCode(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return strings.ToUpper(fmt.Sprintf("%x", b))[:n]
}
