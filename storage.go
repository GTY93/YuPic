package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type R2Config struct {
	AccountID    string
	AccessKeyID  string
	SecretKey    string
	Bucket       string
	Endpoint     string
	PublicDomain string
	Prefix       string
}

func (a *App) r2Config(s Settings) (R2Config, error) {
	secret, err := a.decryptSecret(s.R2SecretKeyEnc)
	if err != nil {
		return R2Config{}, errors.New("R2 密钥解密失败")
	}
	cfg := R2Config{
		AccountID:    strings.TrimSpace(s.R2AccountID),
		AccessKeyID:  strings.TrimSpace(s.R2AccessKeyID),
		SecretKey:    secret,
		Bucket:       strings.TrimSpace(s.R2Bucket),
		Endpoint:     strings.TrimSpace(s.R2Endpoint),
		PublicDomain: strings.TrimSpace(s.R2PublicDomain),
		Prefix:       strings.Trim(strings.TrimSpace(s.R2Prefix), "/"),
	}
	if cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretKey == "" {
		return R2Config{}, errors.New("R2 配置不完整：需要 Access Key ID、Secret Access Key 和 Bucket")
	}
	if cfg.Endpoint == "" {
		if cfg.AccountID == "" {
			return R2Config{}, errors.New("R2 配置不完整：需要 Account ID 或 Endpoint")
		}
		cfg.Endpoint = "https://" + cfg.AccountID + ".r2.cloudflarestorage.com"
	}
	if !strings.HasPrefix(cfg.Endpoint, "http://") && !strings.HasPrefix(cfg.Endpoint, "https://") {
		cfg.Endpoint = "https://" + cfg.Endpoint
	}
	cfg.Endpoint = strings.TrimRight(cfg.Endpoint, "/")
	return cfg, nil
}

func (c R2Config) objectKey(rel string) string {
	rel = strings.TrimLeft(rel, "/")
	if c.Prefix == "" {
		return rel
	}
	return c.Prefix + "/" + rel
}

func (a *App) putObject(storage, rel string, data []byte, contentType string) error {
	if storage == "r2" {
		cfg, err := a.r2Config(a.getSettings())
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return a.r2Put(ctx, cfg, cfg.objectKey(rel), data, contentType)
	}
	return a.writeLocal(rel, data)
}

func (a *App) getObject(storage, rel string) ([]byte, error) {
	if storage == "r2" {
		cfg, err := a.r2Config(a.getSettings())
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return a.r2Get(ctx, cfg, cfg.objectKey(rel))
	}
	abs, err := a.dataPath(rel)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(abs)
}

func (a *App) deleteObject(storage, rel string) error {
	if rel == "" {
		return nil
	}
	if storage == "r2" {
		cfg, err := a.r2Config(a.getSettings())
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return a.r2Delete(ctx, cfg, cfg.objectKey(rel))
	}
	abs, err := a.dataPath(rel)
	if err != nil {
		return err
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *App) verifyObject(storage, rel, sha string) error {
	b, err := a.getObject(storage, rel)
	if err != nil {
		return err
	}
	if sha256Hex(b) != sha {
		return errors.New("文件完整性校验失败")
	}
	return nil
}

func (a *App) writeLocal(rel string, data []byte) error {
	abs, err := a.dataPath(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Join(a.dataDir, "temp"), "put-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		return err
	}
	return nil
}

// ---------------- S3-compatible Cloudflare R2 client (SigV4) ----------------

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

func awsEscapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func (a *App) r2Request(ctx context.Context, cfg R2Config, method, key string, body []byte, contentType string, query string) (*http.Response, error) {
	base, err := url.Parse(cfg.Endpoint)
	if err != nil || base.Host == "" {
		return nil, errors.New("R2 Endpoint 无效")
	}
	canonicalURI := "/" + awsEscapePath(cfg.Bucket)
	if key != "" {
		canonicalURI += "/" + awsEscapePath(key)
	}
	// Preserve any base path in custom endpoints.
	basePath := strings.TrimRight(base.EscapedPath(), "/")
	if basePath != "" && basePath != "/" {
		canonicalURI = basePath + canonicalURI
	}
	target := base.Scheme + "://" + base.Host + canonicalURI
	if query != "" {
		target += "?" + query
	}
	payloadHash := sha256Hex(body)
	if body == nil {
		payloadHash = sha256Hex(nil)
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	host := base.Host

	headerMap := map[string]string{
		"host":                 host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if contentType != "" {
		headerMap["content-type"] = contentType
	}
	names := make([]string, 0, len(headerMap))
	for k := range headerMap {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + strings.TrimSpace(headerMap[k]) + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	canonicalRequest := method + "\n" + canonicalURI + "\n" + query + "\n" + canonHeaders.String() + "\n" + signedHeaders + "\n" + payloadHash
	scope := date + "/auto/s3/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	kDate := hmacSHA256([]byte("AWS4"+cfg.SecretKey), []byte(date))
	kRegion := hmacSHA256(kDate, []byte("auto"))
	kService := hmacSHA256(kRegion, []byte("s3"))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	signature := hex.EncodeToString(hmacSHA256(kSigning, []byte(stringToSign)))
	auth := "AWS4-HMAC-SHA256 Credential=" + cfg.AccessKeyID + "/" + scope + ", SignedHeaders=" + signedHeaders + ", Signature=" + signature

	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return nil, err
	}
	req.Host = host
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", auth)
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	return a.httpClient.Do(req)
}

func r2Error(resp *http.Response) string {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(b))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return fmt.Sprintf("R2 返回 HTTP %d %s", resp.StatusCode, msg)
}

func (a *App) r2Put(ctx context.Context, cfg R2Config, key string, data []byte, contentType string) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	resp, err := a.r2Request(ctx, cfg, http.MethodPut, key, data, contentType, "")
	if err != nil {
		return fmt.Errorf("R2 上传失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return errors.New(r2Error(resp))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func (a *App) r2Get(ctx context.Context, cfg R2Config, key string) ([]byte, error) {
	resp, err := a.r2Request(ctx, cfg, http.MethodGet, key, nil, "", "")
	if err != nil {
		return nil, fmt.Errorf("R2 读取失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(r2Error(resp))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (a *App) r2Delete(ctx context.Context, cfg R2Config, key string) error {
	resp, err := a.r2Request(ctx, cfg, http.MethodDelete, key, nil, "", "")
	if err != nil {
		return fmt.Errorf("R2 删除失败：%w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return errors.New(r2Error(resp))
}

func (a *App) r2Test(ctx context.Context, cfg R2Config) error {
	key := ".yupic-connection-test-" + randomHex(8)
	payload := []byte("yupic-r2-ok")
	if err := a.r2Put(ctx, cfg, key, payload, "text/plain"); err != nil {
		return err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = a.r2Delete(dctx, cfg, key)
	}()
	got, err := a.r2Get(ctx, cfg, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, payload) {
		return errors.New("R2 读写校验不一致")
	}
	return nil
}
