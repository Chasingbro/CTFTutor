package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// BearerField 返回承载 token 的字段：声明顺序里第一个 secret 字段。
func BearerField(a Auth) (CredentialField, error) {
	for _, f := range a.CredentialFields {
		if f.Secret {
			return f, nil
		}
	}
	return CredentialField{}, fmt.Errorf("auth.%s 需要至少一个 secret 凭据字段", a.Mode)
}

// RequiredCredNames 列出该认证器要求用户填写的凭据字段名（前端据此渲染表单）。
func RequiredCredNames(a Auth) []string {
	out := make([]string, 0, len(a.CredentialFields))
	for _, f := range a.CredentialFields {
		out = append(out, f.Name)
	}
	return out
}

func ApplyAuth(req *http.Request, a Auth, path string, creds map[string]string) error {
	pick := func(name string) (string, error) {
		v := strings.TrimSpace(creds[name])
		if v == "" {
			return "", fmt.Errorf("缺少凭据字段 %s", name)
		}
		return v, nil
	}
	header := a.Header
	if header == "" {
		header = "Authorization"
	}
	switch a.Mode {
	case "none", "":
		return nil
	case "bearer", "token-prefix", "custom-header":
		f, err := BearerField(a)
		if err != nil {
			return err
		}
		tok, err := pick(f.Name)
		if err != nil {
			return err
		}
		switch a.Mode {
		case "bearer":
			req.Header.Set(header, "Bearer "+tok)
		case "token-prefix":
			prefix := a.Prefix
			if prefix == "" {
				prefix = "Token"
			}
			req.Header.Set(header, prefix+" "+tok)
		default:
			req.Header.Set(header, tok)
		}
		return nil
	case "cookie-csrf":
		ck, err := pick("cookie")
		if err != nil {
			return err
		}
		csrf, err := pick("csrf_token")
		if err != nil {
			return err
		}
		req.Header.Set("Cookie", ck)
		csrfHeader := a.Header
		if csrfHeader == "" {
			csrfHeader = "CSRF-Token"
		}
		req.Header.Set(csrfHeader, csrf)
		return nil
	case "signed-query":
		params, err := SignParams(a, path, creds, time.Now())
		if err != nil {
			return err
		}
		q := req.URL.Query()
		for k, v := range params {
			q.Set(k, v)
		}
		req.URL.RawQuery = q.Encode()
		return nil
	default:
		return fmt.Errorf("未知 auth.mode: %s", a.Mode)
	}
}

// SignParams 按 sign.expr 求值并把结果映射成 query 参数。
// Sign.Params 的语义是 token → query 参数名，token 只认 key / secret / timestamp / sign。
// {secret} 只在这里出现，调用方拿不到、模板渲染器也拿不到。
func SignParams(a Auth, path string, creds map[string]string, now time.Time) (map[string]string, error) {
	if a.Sign == nil || a.Sign.Algo != "sha256" {
		return nil, fmt.Errorf("signed-query 需要 sign.algo=sha256")
	}
	key := strings.TrimSpace(creds["key"])
	secret := strings.TrimSpace(creds["secret"])
	if key == "" {
		return nil, fmt.Errorf("缺少凭据字段 key")
	}
	if secret == "" {
		return nil, fmt.Errorf("缺少凭据字段 secret")
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	tokens := map[string]string{
		"path":      path,
		"key":       key,
		"secret":    secret,
		"timestamp": ts,
	}
	expr := a.Sign.Expr
	for name, val := range tokens {
		expr = strings.ReplaceAll(expr, "{"+name+"}", val)
	}
	if strings.Contains(expr, "{") {
		return nil, fmt.Errorf("sign.expr 含未知 token: %s", expr)
	}
	sum := sha256.Sum256([]byte(expr))
	tokens["sign"] = hex.EncodeToString(sum[:])

	out := map[string]string{}
	for token, paramName := range a.Sign.Params {
		v, ok := tokens[token]
		if !ok {
			return nil, fmt.Errorf("sign.params 含未知 token: %s", token)
		}
		if token == "secret" {
			return nil, fmt.Errorf("sign.params 不得把 secret 作为 query 参数下发")
		}
		out[paramName] = v
	}
	return out, nil
}
