package helm

import (
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// restClientGetter implements genericclioptions.RESTClientGetter using an
// in-cluster *rest.Config so that Helm SDK actions work inside a controller pod.
type restClientGetter struct {
	config    *rest.Config
	namespace string
}

func (r *restClientGetter) ToRESTConfig() (*rest.Config, error) {
	return r.config, nil
}

func (r *restClientGetter) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	dc, err := discovery.NewDiscoveryClientForConfig(r.config)
	if err != nil {
		return nil, err
	}
	return memory.NewMemCacheClient(dc), nil
}

func (r *restClientGetter) ToRESTMapper() (meta.RESTMapper, error) {
	cached, err := r.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}
	return restmapper.NewDeferredDiscoveryRESTMapper(cached), nil
}

func (r *restClientGetter) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	cfg := clientcmdapi.NewConfig()
	cluster := clientcmdapi.NewCluster()
	cluster.Server = r.config.Host
	cluster.CertificateAuthorityData = r.config.CAData
	cfg.Clusters["in-cluster"] = cluster

	authInfo := clientcmdapi.NewAuthInfo()
	authInfo.Token = r.config.BearerToken
	authInfo.ClientCertificateData = r.config.CertData
	authInfo.ClientKeyData = r.config.KeyData
	cfg.AuthInfos["in-cluster"] = authInfo

	context := clientcmdapi.NewContext()
	context.Cluster = "in-cluster"
	context.AuthInfo = "in-cluster"
	context.Namespace = r.namespace
	cfg.Contexts["in-cluster"] = context
	cfg.CurrentContext = "in-cluster"

	return clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{})
}
