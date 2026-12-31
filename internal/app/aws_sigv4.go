package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func awsURIEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else if c == '/' && !encodeSlash {
			b.WriteByte('/')
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func awsCollapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func awsHMAC(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// signAWSRequest applies AWS Signature Version 4 to req (service/region from cfg) using body bytes for payload hash.
func signAWSRequest(req *http.Request, body []byte, cfg *config.AWSSigV4Config, now time.Time) error {
	if req == nil || cfg == nil || !cfg.Enabled {
		return nil
	}
	if cfg.Region == "" || cfg.Service == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		return fmt.Errorf("awsSigV4 配置不完整")
	}
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	req.Header.Set("X-Amz-Date", amzDate)
	if cfg.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", cfg.SessionToken)
	}
	// Canonical URI + query.
	uri := req.URL.Path
	if uri == "" {
		uri = "/"
	}
	canonicalURI := awsURIEncode(uri, false)
	type kv struct{ k, v string }
	pairs := []kv{}
	for key, vals := range req.URL.Query() {
		if len(vals) == 0 {
			pairs = append(pairs, kv{awsURIEncode(key, true), ""})
			continue
		}
		for _, val := range vals {
			pairs = append(pairs, kv{awsURIEncode(key, true), awsURIEncode(val, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	qparts := make([]string, len(pairs))
	for i, p := range pairs {
		qparts[i] = p.k + "=" + p.v
	}
	canonicalQuery := strings.Join(qparts, "&")

	// Headers to sign: host, content-type, x-amz-date, security token, and any x-amz-* headers present.
	headerVals := map[string]string{}
	headerVals["host"] = host
	if ct := req.Header.Get("Content-Type"); ct != "" {
		headerVals["content-type"] = awsCollapseSpaces(ct)
	}
	headerVals["x-amz-date"] = amzDate
	if tok := req.Header.Get("X-Amz-Security-Token"); tok != "" {
		headerVals["x-amz-security-token"] = awsCollapseSpaces(tok)
	}
	for k, vals := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") && len(vals) > 0 {
			if _, ok := headerVals[lk]; !ok {
				headerVals[lk] = awsCollapseSpaces(strings.Join(vals, ","))
			}
		}
	}
	names := make([]string, 0, len(headerVals))
	for k := range headerVals {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + headerVals[k] + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	payloadSum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(payloadSum[:])
	canonicalRequest := req.Method + "\n" + canonicalURI + "\n" + canonicalQuery + "\n" + ch.String() + "\n" + signedHeaders + "\n" + payloadHash
	crSum := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/" + cfg.Region + "/" + cfg.Service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(crSum[:])
	kDate := awsHMAC([]byte("AWS4"+cfg.SecretKey), dateStamp)
	kRegion := awsHMAC(kDate, cfg.Region)
	kService := awsHMAC(kRegion, cfg.Service)
	kSigning := awsHMAC(kService, "aws4_request")
	signature := hex.EncodeToString(awsHMAC(kSigning, stringToSign))
	auth := "AWS4-HMAC-SHA256 Credential=" + cfg.AccessKey + "/" + scope + ", SignedHeaders=" + signedHeaders + ", Signature=" + signature
	req.Header.Set("Authorization", auth)
	_ = url.URL{}
	return nil
}
