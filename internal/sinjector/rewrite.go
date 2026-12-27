package sinjector

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	secretstore "github.com/accuknox/agentz/internal/secret"
)

const (
	maxSecretNameLen = 128
)

type secretResolver interface {
	resolve(context.Context, string) (resolvedSecret, error)
}

type resolvedSecret struct {
	value string
	hosts []string
}

type requestSecrets struct {
	secretResolver
	values map[string]resolvedSecret
}

func (r *requestSecrets) resolve(ctx context.Context, name string) (resolvedSecret, error) {
	if value, ok := r.values[name]; ok {
		return value, nil
	}
	value, err := r.secretResolver.resolve(ctx, name)
	if err == nil {
		if r.values == nil {
			r.values = make(map[string]resolvedSecret)
		}
		r.values[name] = value
	}
	return value, err
}

// replaceSecretRefs substitutes each well-formed placeholder in src whose
// secret may be sent to target, leaving every other placeholder as written.
// inPath also refuses values that would change a URL path's structure.
func replaceSecretRefs(ctx context.Context, src string, res secretResolver, target string, inPath bool) (string, bool) {
	if !strings.Contains(src, secretstore.PlaceholderPrefix) {
		return src, false
	}

	var out strings.Builder
	var changed bool
	for len(src) > 0 {
		idx := strings.Index(src, secretstore.PlaceholderPrefix)
		if idx < 0 {
			out.WriteString(src)
			break
		}

		out.WriteString(src[:idx])
		nameStart := idx + len(secretstore.PlaceholderPrefix)
		if nameStart >= len(src) || !isSecretNameFirstByte(src[nameStart]) {
			slog.WarnContext(ctx, "invalid secret placeholder", slog.String("reason", "bad first byte"), slog.Bool("path", inPath))
			out.WriteString(src[idx : idx+len(secretstore.PlaceholderPrefix)])
			src = src[idx+len(secretstore.PlaceholderPrefix):]
			continue
		}
		nameEnd := nameStart
		for nameEnd < len(src) && nameEnd-nameStart < maxSecretNameLen && isSecretNameByte(src[nameEnd]) {
			nameEnd++
		}
		tooLong := nameEnd-nameStart == maxSecretNameLen && nameEnd < len(src) && isSecretNameByte(src[nameEnd])
		if tooLong {
			slog.WarnContext(ctx, "secret placeholder name is too long", slog.Bool("path", inPath))
			out.WriteString(src[idx : idx+len(secretstore.PlaceholderPrefix)])
			src = src[idx+len(secretstore.PlaceholderPrefix):]
			continue
		}
		name := src[nameStart:nameEnd]
		if nameEnd < len(src) && !isPlaceholderDelimiter(src[nameEnd]) {
			slog.WarnContext(ctx, "invalid secret placeholder delimiter", slog.String("name", name), slog.Bool("path", inPath))
			out.WriteString(src[idx : idx+len(secretstore.PlaceholderPrefix)])
			src = src[idx+len(secretstore.PlaceholderPrefix):]
			continue
		}

		secret, err := res.resolve(ctx, name)
		if err != nil {
			slog.WarnContext(ctx, "failed to resolve secret", slog.String("name", name), slog.Bool("path", inPath), slog.Any("err", err))
			out.WriteString(src[idx:nameEnd])
			src = src[nameEnd:]
			continue
		}
		if !SecretHostMatches(target, secret.hosts) {
			slog.WarnContext(ctx, "secret host mismatch", slog.String("name", name), slog.Bool("path", inPath), slog.String("host", target))
			out.WriteString(src[idx:nameEnd])
			src = src[nameEnd:]
			continue
		}
		err = ValidateSecretValue(secret.value)
		if err == nil && inPath {
			err = validatePathSecret(secret.value)
		}
		if err != nil {
			slog.WarnContext(ctx, "secret value is invalid", slog.String("name", name), slog.Bool("path", inPath), slog.Any("err", err))
			out.WriteString(src[idx:nameEnd])
			src = src[nameEnd:]
			continue
		}
		out.WriteString(secret.value)
		changed = true
		src = src[nameEnd:]
	}

	return out.String(), changed
}

func validatePathSecret(value string) error {
	control := strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
	if control || strings.Contains(value, "..") || strings.ContainsAny(value, "/\\?#") {
		return errors.New("secret is unsafe for url path")
	}
	return nil
}

// ValidateSecretValue reports whether value can be sent in a request.
func ValidateSecretValue(value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return errBadSecret
	}
	return nil
}

func isSecretNameFirstByte(b byte) bool {
	return b == '_' || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func isSecretNameByte(b byte) bool {
	return isSecretNameFirstByte(b) || (b >= '0' && b <= '9')
}

func isPlaceholderDelimiter(b byte) bool {
	if b <= ' ' {
		return true
	}
	return strings.ContainsRune("\"'`,;:./\\?&=#[]{}()<>", rune(b))
}
