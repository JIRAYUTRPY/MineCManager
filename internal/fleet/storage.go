package fleet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

var (
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// storageKeys are the S3 credentials in use: explicit keys, or for R2 keys derived from the
// Cloudflare API token (access key ID = token ID, secret = SHA-256 of the token value).
func storageKeys(c Cloud) (string, string) {
	st := c.Storage
	if st.Provider == "r2" && st.Derived && st.AccessKey == "" && c.TokenID != "" && c.OAuth == nil {
		sum := sha256.Sum256([]byte(c.Token))
		return c.TokenID, hex.EncodeToString(sum[:])
	}
	return st.AccessKey, st.SecretKey
}
func storageProviderName(p string) string {
	return map[string]string{"r2": "Cloudflare R2", "s3": "AWS S3", "custom": "S3-compatible"}[p]
}
func storageClient(c Cloud) (*s3.Client, error) {
	st := c.Storage
	access, secret := storageKeys(c)
	if st.Bucket == "" || access == "" || secret == "" {
		return nil, errors.New("configure cloud storage (bucket and credentials) on the Hosting page first")
	}
	o := s3.Options{Credentials: credentials.NewStaticCredentialsProvider(access, secret, ""), RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired}
	switch st.Provider {
	case "r2":
		if !cfID.MatchString(c.Account) {
			return nil, errors.New("connect the Cloudflare account that owns the R2 bucket")
		}
		o.Region, o.BaseEndpoint, o.UsePathStyle = "auto", aws.String("https://"+c.Account+".r2.cloudflarestorage.com"), true
	case "s3":
		o.Region = st.Region
	case "custom":
		o.Region, o.BaseEndpoint, o.UsePathStyle = firstNonEmpty(st.Region, "us-east-1"), aws.String(st.Endpoint), true
	default:
		return nil, errors.New("choose a storage provider")
	}
	return s3.New(o), nil
}

// validStorage checks a storage form; secrets left empty keep the stored ones.
func validStorage(st Storage) error {
	switch st.Provider {
	case "r2":
	case "s3":
		if !regionName.MatchString(st.Region) {
			return errors.New("AWS region required, e.g. ap-southeast-1")
		}
	case "custom":
		u, e := url.Parse(st.Endpoint)
		if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return errors.New("endpoint must be a base URL such as https://s3.example.com")
		}
		if st.Region != "" && !regionName.MatchString(st.Region) {
			return errors.New("invalid region")
		}
	default:
		return errors.New("provider must be r2, s3 or custom")
	}
	if !bucketName.MatchString(st.Bucket) {
		return errors.New("bucket: 3-63 lowercase letters, digits, . or -")
	}
	if (st.Provider != "r2" || st.AccessKey != "") && (st.AccessKey == "" || st.SecretKey == "") {
		return errors.New("access key ID and secret access key required")
	}
	if len(st.AccessKey) > 256 || len(st.SecretKey) > 256 || strings.ContainsAny(st.AccessKey+st.SecretKey, " \r\n\t") {
		return errors.New("invalid access key")
	}
	return nil
}
func uploadURL(ctx context.Context, c Cloud, key string) (string, error) {
	client, e := storageClient(c)
	if e != nil {
		return "", e
	}
	signed, e := s3.NewPresignClient(client).PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &c.Storage.Bucket, Key: &key}, func(o *s3.PresignOptions) { o.Expires = time.Hour })
	if e != nil {
		return "", errors.New("storage signing failed")
	}
	return signed.URL, nil
}

// r2Read lists managed backups or signs a download link (any provider; the action names predate S3).
func (s *Service) r2Read(ctx context.Context, c Cloud, q map[string]any, action string) (json.RawMessage, error) {
	client, e := storageClient(c)
	if e != nil {
		return nil, e
	}
	if action == "r2-list" {
		prefix := "minecmanager/"
		out, e := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &c.Storage.Bucket, Prefix: &prefix, MaxKeys: aws.Int32(1000)})
		if e != nil {
			return nil, errors.New("storage list failed; verify bucket permissions")
		}
		return json.Marshal(out)
	}
	key := stringField(q, "key")
	if !strings.HasPrefix(key, "minecmanager/") || strings.Contains(key, "..") {
		return nil, errors.New("invalid managed backup key")
	}
	signed, e := s3.NewPresignClient(client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &c.Storage.Bucket, Key: &key}, func(o *s3.PresignOptions) { o.Expires = 10 * time.Minute })
	if e != nil {
		return nil, errors.New("storage signing failed")
	}
	return json.Marshal(map[string]string{"url": signed.URL, "expires": "10 minutes; treat as a secret"})
}

// storageTest writes, reads back and deletes a probe object to prove the credentials work.
func (s *Service) storageTest(ctx context.Context, c Cloud) (json.RawMessage, error) {
	client, e := storageClient(c)
	if e != nil {
		return nil, e
	}
	key := "minecmanager/.probe-" + newID()[:12]
	body := []byte("MineCManager storage probe")
	logf(ctx, "เขียนไฟล์ทดสอบ %s ไป %s bucket %s", key, storageProviderName(c.Storage.Provider), c.Storage.Bucket)
	if _, e = client.PutObject(ctx, &s3.PutObjectInput{Bucket: &c.Storage.Bucket, Key: &key, Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body)))}); e != nil {
		return nil, errors.New("write failed: check the bucket name and that the key may write objects")
	}
	logf(ctx, "อ่านกลับ")
	head, e := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &c.Storage.Bucket, Key: &key})
	if e != nil || head.ContentLength == nil || *head.ContentLength != int64(len(body)) {
		return nil, errors.New("read back failed")
	}
	logf(ctx, "ลบไฟล์ทดสอบ")
	if _, e = client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &c.Storage.Bucket, Key: &key}); e != nil {
		return nil, errors.New("delete failed: the key needs object delete permission for backup retention")
	}
	return json.Marshal(map[string]any{"ok": true, "provider": storageProviderName(c.Storage.Provider), "bucket": c.Storage.Bucket})
}

type r2Bucket struct {
	Name     string `json:"name"`
	Location string `json:"location,omitempty"`
}

func (s *Service) r2Buckets(ctx context.Context, c Cloud) ([]r2Bucket, error) {
	var out struct {
		Buckets []r2Bucket `json:"buckets"`
	}
	if e := s.cfResult(ctx, c, "GET", "/accounts/"+c.Account+"/r2/buckets?per_page=100", nil, &out); e != nil {
		return nil, e
	}
	if out.Buckets == nil {
		out.Buckets = []r2Bucket{}
	}
	return out.Buckets, nil
}
