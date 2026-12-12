package clusters

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"golang.org/x/oauth2"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/transport"
)

// eksTokenHelper is the exec command in the kubeconfigs terraform-runner
// writes for EKS clusters. The binary ships only in host-cluster-controller's
// image; here the same token is made in-process.
const eksTokenHelper = "/eks-token-helper"

var errUnsafeKubeconfig = errors.New("this kubeconfig can't be used")

// restConfig builds a client config from a registered cluster's kubeconfig.
//
// A kubeconfig comes from outside, and client-go will run commands and read
// files it names. Either would happen inside this pod, which can reach every
// cluster: a command runs with our access, and a file reference can send our
// own service account token to the cluster's server. So neither is allowed,
// except the EKS token helper, which is replaced rather than run.
//
// The checks run on the parsed file, before client-go builds a config:
// building one already reads the files it names.
func restConfig(raw []byte) (*rest.Config, error) {
	kc, err := clientcmd.Load(raw)
	if err != nil {
		return nil, err
	}
	if err := checkKubeconfig(kc); err != nil {
		return nil, err
	}
	cfg, err := clientcmd.NewDefaultClientConfig(*kc, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, err
	}
	switch {
	case cfg.AuthProvider != nil:
		return nil, fmt.Errorf("%w: auth-provider is not supported", errUnsafeKubeconfig)
	case cfg.BearerTokenFile != "", cfg.CAFile != "", cfg.CertFile != "", cfg.KeyFile != "":
		return nil, fmt.Errorf("%w: it refers to files; embed the data instead", errUnsafeKubeconfig)
	case cfg.ExecProvider == nil:
		return cfg, nil
	case cfg.ExecProvider.Command != eksTokenHelper:
		return nil, fmt.Errorf("%w: it runs a command (%q)", errUnsafeKubeconfig, cfg.ExecProvider.Command)
	}

	src, err := newEKSTokenSource(cfg.ExecProvider)
	if err != nil {
		return nil, err
	}
	cfg.ExecProvider = nil
	cfg.Wrap(transport.ResettableTokenSourceWrapTransport(transport.NewCachedTokenSource(src)))
	return cfg, nil
}

// checkKubeconfig refuses every entry, not only the current context's, so
// nothing unsafe is left in a file that is used again later.
func checkKubeconfig(kc *clientcmdapi.Config) error {
	for name, c := range kc.Clusters {
		if c.CertificateAuthority != "" {
			return fmt.Errorf("%w: cluster %q refers to a CA file; embed the data instead", errUnsafeKubeconfig, name)
		}
	}
	for name, u := range kc.AuthInfos {
		switch {
		case u.AuthProvider != nil:
			return fmt.Errorf("%w: user %q uses an auth-provider", errUnsafeKubeconfig, name)
		case u.TokenFile != "", u.ClientCertificate != "", u.ClientKey != "":
			return fmt.Errorf("%w: user %q refers to files; embed the data instead", errUnsafeKubeconfig, name)
		case u.Exec != nil && u.Exec.Command != eksTokenHelper:
			return fmt.Errorf("%w: user %q runs a command (%q)", errUnsafeKubeconfig, name, u.Exec.Command)
		}
	}
	return nil
}

// EKS accepts a token for 15 minutes after it is signed; renew a minute early.
const eksTokenLife = 14 * time.Minute

// eksTokenSource makes EKS bearer tokens: a pre-signed sts:GetCallerIdentity
// URL that names the cluster, base64-encoded.
type eksTokenSource struct {
	cluster string
	presign *sts.PresignClient
	now     func() time.Time
}

func newEKSTokenSource(exec *clientcmdapi.ExecConfig) (*eksTokenSource, error) {
	env := map[string]string{}
	for _, e := range exec.Env {
		env[e.Name] = e.Value
	}
	// Never our own credentials: without the kubeconfig's, it can't be used.
	for _, k := range []string{"EKS_CLUSTER_NAME", "AWS_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		if env[k] == "" {
			return nil, fmt.Errorf("EKS kubeconfig has no %s", k)
		}
	}
	cluster := env["EKS_CLUSTER_NAME"]
	client := sts.NewFromConfig(aws.Config{
		Region: env["AWS_REGION"],
		Credentials: credentials.NewStaticCredentialsProvider(
			env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"], env["AWS_SESSION_TOKEN"]),
	}, func(o *sts.Options) {
		o.APIOptions = append(o.APIOptions,
			smithyhttp.SetHeaderValue("x-k8s-aws-id", cluster),
			smithyhttp.SetHeaderValue("X-Amz-Expires", "60"))
	})
	return &eksTokenSource{cluster: cluster, presign: sts.NewPresignClient(client), now: time.Now}, nil
}

// Token implements oauth2.TokenSource.
func (s *eksTokenSource) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := s.presign.PresignGetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return nil, fmt.Errorf("signing a token for EKS cluster %s: %w", s.cluster, err)
	}
	return &oauth2.Token{
		AccessToken: "k8s-aws-v1." + base64.RawURLEncoding.EncodeToString([]byte(req.URL)),
		Expiry:      s.now().Add(eksTokenLife),
	}, nil
}
