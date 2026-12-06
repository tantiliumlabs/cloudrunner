// Package s3store implements ports.ArtifactStore on AWS S3: one bucket for
// every tenant's pipeline artifacts and archived logs, a key prefix per
// tenant, and an IAM user per tenant whose policy only reaches that prefix.
//
// IAM users rather than roles because the host cluster is self-managed
// (kubeadm), so neither IRSA nor EKS Pod Identity is available to hand
// pods short-lived, namespace-scoped credentials; Argo's executor reads the
// tenant's access key from the namespace's artifact-creds Secret. Every
// tenant user is created under a fixed IAM path with a permissions boundary
// that only allows this bucket, and workflow-manager's own IAM policy
// (terraform: data-pipelines.tf) can create users only with that boundary --
// so even workflow-manager's credentials can't mint anything broader.
package s3store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// Config locates the bucket and the IAM conventions for tenant users.
type Config struct {
	Bucket string
	Region string
	// UserPath is the IAM path every tenant user is created under, e.g.
	// "/kubeopera-data-tenants/" -- workflow-manager's IAM policy only
	// covers users on it.
	UserPath string
	// UserPrefix starts every tenant user name, e.g. "dev-kd" (keeps
	// environments sharing an AWS account apart).
	UserPrefix string
	// BoundaryARN is the permissions boundary every tenant user gets.
	BoundaryARN string
}

type Store struct {
	cfg Config
	s3  *s3.Client
	iam *iam.Client
}

// New uses the default AWS credential chain (AWS_ACCESS_KEY_ID /
// AWS_SECRET_ACCESS_KEY from workflow-manager's Secret).
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Bucket == "" || cfg.Region == "" || cfg.BoundaryARN == "" {
		return nil, fmt.Errorf("bucket, region and permissions boundary are required")
	}
	if cfg.UserPath == "" {
		cfg.UserPath = "/kubeopera-data-tenants/"
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return &Store{cfg: cfg, s3: s3.NewFromConfig(awsCfg), iam: iam.NewFromConfig(awsCfg)}, nil
}

func (s *Store) Bucket() string   { return s.cfg.Bucket }
func (s *Store) Region() string   { return s.cfg.Region }
func (s *Store) Endpoint() string { return "s3.amazonaws.com" }
func (s *Store) Insecure() bool   { return false }

// Check confirms the bucket is reachable with these credentials. The
// bucket itself and its expiry rule are managed by terraform.
func (s *Store) Check(ctx context.Context) error {
	_, err := s.s3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.cfg.Bucket)})
	return err
}

// UserName is the tenant's IAM user name: prefix plus the namespace's
// tenant part, hashed if that would exceed IAM's 64-character limit.
func UserName(prefix, namespace string) string {
	name := prefix + "-" + strings.TrimPrefix(namespace, domain.DataNamespacePrefix)
	if len(name) <= 64 {
		return name
	}
	sum := sha256.Sum256([]byte(namespace))
	return prefix + "-" + hex.EncodeToString(sum[:])[:24]
}

// TenantPolicy is the tenant user's inline policy: read, write and list
// under its own artifact prefix and its ML scratch prefix (checkpoints,
// datasets), read and list its registered models -- which only
// workflow-manager writes, so registered versions are immutable to the
// tenant -- and nothing else.
func TenantPolicy(bucket, prefix string) (string, error) {
	rw := []string{fmt.Sprintf("arn:aws:s3:::%s/%s*", bucket, prefix)}
	list := []string{prefix + "*"}
	var models []string
	if ns := strings.TrimSuffix(strings.TrimPrefix(prefix, "tenants/"), "/"); strings.HasPrefix(prefix, "tenants/") && ns != "" {
		dataNS := domain.DataNamespacePrefix + ns
		scratch, model := domain.MLScratchPrefix(dataNS), domain.ModelPrefix(dataNS)
		rw = append(rw, fmt.Sprintf("arn:aws:s3:::%s/%s*", bucket, scratch))
		models = []string{fmt.Sprintf("arn:aws:s3:::%s/%s*", bucket, model)}
		list = append(list, scratch+"*", model+"*")
	}
	statements := []map[string]interface{}{
		{
			"Effect": "Allow",
			"Action": []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject",
				"s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"},
			"Resource": rw,
		},
	}
	if len(models) > 0 {
		statements = append(statements, map[string]interface{}{
			"Effect": "Allow", "Action": []string{"s3:GetObject"}, "Resource": models,
		})
	}
	doc := map[string]interface{}{
		"Version": "2012-10-17",
		"Statement": append(statements, []map[string]interface{}{
			{
				"Effect":    "Allow",
				"Action":    []string{"s3:ListBucket"},
				"Resource":  []string{"arn:aws:s3:::" + bucket},
				"Condition": map[string]interface{}{"StringLike": map[string]interface{}{"s3:prefix": list}},
			},
			{
				"Effect":   "Allow",
				"Action":   []string{"s3:GetBucketLocation"},
				"Resource": []string{"arn:aws:s3:::" + bucket},
			},
		}...),
	}
	b, err := json.Marshal(doc)
	return string(b), err
}

const policyName = "kubeopera-data-artifacts"

// EnsureTenantCredentials makes sure the tenant's IAM user exists with the
// prefix policy and returns usable access keys: the existing ones when
// they're still attached to the user, otherwise a fresh key (dropping the
// oldest when the user already has IAM's maximum of two).
func (s *Store) EnsureTenantCredentials(ctx context.Context, tenantID, namespace, prefix string, existing *ports.ArtifactCredentials) (ports.ArtifactCredentials, error) {
	user := UserName(s.cfg.UserPrefix, namespace)
	if _, err := s.iam.GetUser(ctx, &iam.GetUserInput{UserName: aws.String(user)}); err != nil {
		var nse *iamtypes.NoSuchEntityException
		if !errors.As(err, &nse) {
			return ports.ArtifactCredentials{}, fmt.Errorf("get IAM user %s: %w", user, err)
		}
		_, err := s.iam.CreateUser(ctx, &iam.CreateUserInput{
			UserName:            aws.String(user),
			Path:                aws.String(s.cfg.UserPath),
			PermissionsBoundary: aws.String(s.cfg.BoundaryARN),
			Tags: []iamtypes.Tag{
				{Key: aws.String("kubeopera.io/tenant-id"), Value: aws.String(tenantID)},
				{Key: aws.String("kubeopera.io/namespace"), Value: aws.String(namespace)},
			},
		})
		var exists *iamtypes.EntityAlreadyExistsException
		if err != nil && !errors.As(err, &exists) {
			return ports.ArtifactCredentials{}, fmt.Errorf("create IAM user %s: %w", user, err)
		}
	}

	policy, err := TenantPolicy(s.cfg.Bucket, prefix)
	if err != nil {
		return ports.ArtifactCredentials{}, err
	}
	if _, err := s.iam.PutUserPolicy(ctx, &iam.PutUserPolicyInput{
		UserName: aws.String(user), PolicyName: aws.String(policyName), PolicyDocument: aws.String(policy),
	}); err != nil {
		return ports.ArtifactCredentials{}, fmt.Errorf("put IAM policy for %s: %w", user, err)
	}

	keys, err := s.iam.ListAccessKeys(ctx, &iam.ListAccessKeysInput{UserName: aws.String(user)})
	if err != nil {
		return ports.ArtifactCredentials{}, fmt.Errorf("list access keys of %s: %w", user, err)
	}
	if existing != nil {
		for _, k := range keys.AccessKeyMetadata {
			if aws.ToString(k.AccessKeyId) == existing.AccessKey && k.Status == iamtypes.StatusTypeActive {
				return *existing, nil
			}
		}
	}
	if len(keys.AccessKeyMetadata) >= 2 {
		sort.Slice(keys.AccessKeyMetadata, func(i, j int) bool {
			return aws.ToTime(keys.AccessKeyMetadata[i].CreateDate).Before(aws.ToTime(keys.AccessKeyMetadata[j].CreateDate))
		})
		oldest := keys.AccessKeyMetadata[0].AccessKeyId
		if _, err := s.iam.DeleteAccessKey(ctx, &iam.DeleteAccessKeyInput{UserName: aws.String(user), AccessKeyId: oldest}); err != nil {
			return ports.ArtifactCredentials{}, fmt.Errorf("rotate access keys of %s: %w", user, err)
		}
	}
	created, err := s.iam.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String(user)})
	if err != nil {
		return ports.ArtifactCredentials{}, fmt.Errorf("create access key for %s: %w", user, err)
	}
	// A new IAM key takes a few seconds to be accepted by S3; the first
	// pipeline run is never that fast, but give it a head start anyway.
	time.Sleep(2 * time.Second)
	return ports.ArtifactCredentials{
		AccessKey: aws.ToString(created.AccessKey.AccessKeyId),
		SecretKey: aws.ToString(created.AccessKey.SecretAccessKey),
	}, nil
}

func (s *Store) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	out, err := s.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.cfg.Bucket), Key: aws.String(key)})
	if err != nil {
		return nil, 0, err
	}
	return out.Body, aws.ToInt64(out.ContentLength), nil
}

// Stat reports whether key is an object, and its size.
func (s *Store) Stat(ctx context.Context, key string) (bool, int64, error) {
	out, err := s.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.cfg.Bucket), Key: aws.String(key)})
	if err != nil {
		var nf *s3types.NotFound
		var nsk *s3types.NoSuchKey
		if errors.As(err, &nf) || errors.As(err, &nsk) {
			return false, 0, nil
		}
		return false, 0, err
	}
	return true, aws.ToInt64(out.ContentLength), nil
}

// List returns the keys under prefix (at most max).
func (s *Store) List(ctx context.Context, prefix string, max int) ([]string, error) {
	var keys []string
	p := s3.NewListObjectsV2Paginator(s.s3, &s3.ListObjectsV2Input{Bucket: aws.String(s.cfg.Bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
			if len(keys) > max {
				return nil, fmt.Errorf("more than %d objects under %s", max, prefix)
			}
		}
	}
	return keys, nil
}

// Copy copies one object within the bucket (server-side).
func (s *Store) Copy(ctx context.Context, src, dst string) error {
	_, err := s.s3.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(s.cfg.Bucket),
		Key:        aws.String(dst),
		CopySource: aws.String(s.cfg.Bucket + "/" + url.PathEscape(src)),
	})
	return err
}

// Put writes a small object.
func (s *Store) Put(ctx context.Context, key, contentType string, body []byte) error {
	_, err := s.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.cfg.Bucket), Key: aws.String(key), ContentType: aws.String(contentType),
		Body: bytes.NewReader(body),
	})
	return err
}
