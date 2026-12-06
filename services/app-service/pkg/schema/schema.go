package schema

type Schema struct {
	App       AppSpec       `json:"app,omitempty" yaml:"app,omitempty"`
	Resources ResourcesSpec `json:"resources,omitempty" yaml:"resources,omitempty"`
}

type AppSpec struct {
	Name                      string                      `json:"name,omitempty" yaml:"name,omitempty"`
	Namespace                 string                      `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Type                      string                      `json:"type,omitempty" yaml:"type,omitempty"`
	Labels                    map[string]string           `json:"labels,omitempty" yaml:"labels,omitempty"`
	Annotations               map[string]string           `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	PodAnnotations            map[string]string           `json:"podAnnotations,omitempty" yaml:"podAnnotations,omitempty"`
	Replicas                  *int32                      `json:"replicas,omitempty" yaml:"replicas,omitempty"`
	Service                   ServiceSpec                 `json:"service,omitempty" yaml:"service,omitempty"`
	Ingress                   IngressSpec                 `json:"ingress,omitempty" yaml:"ingress,omitempty"`
	Containers                []ContainerSpec             `json:"containers,omitempty" yaml:"containers,omitempty"`
	InitContainers            []ContainerSpec             `json:"initContainers,omitempty" yaml:"initContainers,omitempty"`
	Volumes                   []VolumeSpec                `json:"volumes,omitempty" yaml:"volumes,omitempty"`
	ConfigMaps                []KeyValueSpec              `json:"configMaps,omitempty" yaml:"configMaps,omitempty"`
	Secrets                   []SecretSpec                `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	RBAC                      RBACSpec                    `json:"rbac,omitempty" yaml:"rbac,omitempty"`
	Deployment                DeploymentSpec              `json:"deployment,omitempty" yaml:"deployment,omitempty"`
	StatefulSet               StatefulSetSpec             `json:"statefulSet,omitempty" yaml:"statefulSet,omitempty"`
	Job                       JobSpec                     `json:"job,omitempty" yaml:"job,omitempty"`
	CronJob                   CronJobSpec                 `json:"cronJob,omitempty" yaml:"cronJob,omitempty"`
	Autoscaling               HPASpec                     `json:"autoscaling,omitempty" yaml:"autoscaling,omitempty"`
	ScaledObject              ScaledObjectSpec            `json:"scaledObject,omitempty" yaml:"scaledObject,omitempty"`
	PodDisruptionBudget       PDBSpec                     `json:"podDisruptionBudget,omitempty" yaml:"podDisruptionBudget,omitempty"`
	NetworkPolicy             NetworkPolicySpec           `json:"networkPolicy,omitempty" yaml:"networkPolicy,omitempty"`
	ServiceMonitor            ServiceMonitorSpec          `json:"serviceMonitor,omitempty" yaml:"serviceMonitor,omitempty"`
	PersistentVolumeClaims    []PersistentVolumeClaimSpec `json:"persistentVolumeClaims,omitempty" yaml:"persistentVolumeClaims,omitempty"`
	ImagePullSecrets          []string                    `json:"imagePullSecrets,omitempty" yaml:"imagePullSecrets,omitempty"`
	NodeSelector              map[string]string           `json:"nodeSelector,omitempty" yaml:"nodeSelector,omitempty"`
	Tolerations               []Toleration                `json:"tolerations,omitempty" yaml:"tolerations,omitempty"`
	TopologySpreadConstraints []TopologySpreadConstraint  `json:"topologySpreadConstraints,omitempty" yaml:"topologySpreadConstraints,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Affinity                      map[string]interface{} `json:"affinity,omitempty" yaml:"affinity,omitempty"`
	SecurityContext               *PodSecurityContext    `json:"securityContext,omitempty" yaml:"securityContext,omitempty"`
	HostNetwork                   bool                   `json:"hostNetwork,omitempty" yaml:"hostNetwork,omitempty"`
	DNSPolicy                     string                 `json:"dnsPolicy,omitempty" yaml:"dnsPolicy,omitempty"`
	TerminationGracePeriodSeconds *int64                 `json:"terminationGracePeriodSeconds,omitempty" yaml:"terminationGracePeriodSeconds,omitempty"`
}

type ResourcesSpec struct {
	Include []string `json:"include,omitempty" yaml:"include,omitempty"`
}

type ContainerSpec struct {
	Name            string                    `json:"name,omitempty" yaml:"name,omitempty"`
	Image           string                    `json:"image,omitempty" yaml:"image,omitempty"`
	ImagePullPolicy string                    `json:"imagePullPolicy,omitempty" yaml:"imagePullPolicy,omitempty"`
	WorkingDir      string                    `json:"workingDir,omitempty" yaml:"workingDir,omitempty"`
	Command         []string                  `json:"command,omitempty" yaml:"command,omitempty"`
	Args            []string                  `json:"args,omitempty" yaml:"args,omitempty"`
	Ports           []ContainerPort           `json:"ports,omitempty" yaml:"ports,omitempty"`
	Env             []EnvVar                  `json:"env,omitempty" yaml:"env,omitempty"`
	EnvFrom         []EnvFromSource           `json:"envFrom,omitempty" yaml:"envFrom,omitempty"`
	VolumeMounts    []VolumeMount             `json:"volumeMounts,omitempty" yaml:"volumeMounts,omitempty"`
	Resources       ResourceRequests          `json:"resources,omitempty" yaml:"resources,omitempty"`
	LivenessProbe   *Probe                    `json:"livenessProbe,omitempty" yaml:"livenessProbe,omitempty"`
	ReadinessProbe  *Probe                    `json:"readinessProbe,omitempty" yaml:"readinessProbe,omitempty"`
	StartupProbe    *Probe                    `json:"startupProbe,omitempty" yaml:"startupProbe,omitempty"`
	Lifecycle       *Lifecycle                `json:"lifecycle,omitempty" yaml:"lifecycle,omitempty"`
	SecurityContext *ContainerSecurityContext `json:"securityContext,omitempty" yaml:"securityContext,omitempty"`
}

type ContainerPort struct {
	Name          string `json:"name,omitempty" yaml:"name,omitempty"`
	ContainerPort int32  `json:"containerPort,omitempty" yaml:"containerPort,omitempty"`
	Protocol      string `json:"protocol,omitempty" yaml:"protocol,omitempty"`
}

type EnvVar struct {
	Name      string        `json:"name,omitempty" yaml:"name,omitempty"`
	Value     string        `json:"value,omitempty" yaml:"value,omitempty"`
	ValueFrom *EnvValueFrom `json:"valueFrom,omitempty" yaml:"valueFrom,omitempty"`
}

type EnvValueFrom struct {
	ConfigMapKeyRef *KeyRef `json:"configMapKeyRef,omitempty" yaml:"configMapKeyRef,omitempty"`
	SecretKeyRef    *KeyRef `json:"secretKeyRef,omitempty" yaml:"secretKeyRef,omitempty"`
}

type EnvFromSource struct {
	Prefix       string   `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	ConfigMapRef *NameRef `json:"configMapRef,omitempty" yaml:"configMapRef,omitempty"`
	SecretRef    *NameRef `json:"secretRef,omitempty" yaml:"secretRef,omitempty"`
}

type NameRef struct {
	Name     string `json:"name,omitempty" yaml:"name,omitempty"`
	Optional *bool  `json:"optional,omitempty" yaml:"optional,omitempty"`
}

type KeyRef struct {
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	Key  string `json:"key,omitempty" yaml:"key,omitempty"`
}

type ResourceRequests struct {
	Requests ResourceList `json:"requests,omitempty" yaml:"requests,omitempty"`
	Limits   ResourceList `json:"limits,omitempty" yaml:"limits,omitempty"`
}

type ResourceList struct {
	CPU     string `json:"cpu,omitempty" yaml:"cpu,omitempty"`
	Memory  string `json:"memory,omitempty" yaml:"memory,omitempty"`
	Storage string `json:"storage,omitempty" yaml:"storage,omitempty"`
}

type VolumeSpec struct {
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Config   map[string]interface{} `json:"config,omitempty" yaml:"config,omitempty"`
	Mounts   []VolumeMount          `json:"mounts,omitempty" yaml:"mounts,omitempty"`
	ReadOnly bool                   `json:"readOnly,omitempty" yaml:"readOnly,omitempty"`
}

type VolumeMount struct {
	Name      string `json:"name,omitempty" yaml:"name,omitempty"`
	MountPath string `json:"mountPath,omitempty" yaml:"mountPath,omitempty"`
	SubPath   string `json:"subPath,omitempty" yaml:"subPath,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty" yaml:"readOnly,omitempty"`
}

type Probe struct {
	InitialDelaySeconds int32            `json:"initialDelaySeconds,omitempty" yaml:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int32            `json:"periodSeconds,omitempty" yaml:"periodSeconds,omitempty"`
	TimeoutSeconds      int32            `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
	SuccessThreshold    int32            `json:"successThreshold,omitempty" yaml:"successThreshold,omitempty"`
	FailureThreshold    int32            `json:"failureThreshold,omitempty" yaml:"failureThreshold,omitempty"`
	HTTPGet             *HTTPGetAction   `json:"httpGet,omitempty" yaml:"httpGet,omitempty"`
	TCPSocket           *TCPSocketAction `json:"tcpSocket,omitempty" yaml:"tcpSocket,omitempty"`
	Exec                *ExecAction      `json:"exec,omitempty" yaml:"exec,omitempty"`
}

type HTTPGetAction struct {
	Path        string       `json:"path,omitempty" yaml:"path,omitempty"`
	Port        int32        `json:"port,omitempty" yaml:"port,omitempty"`
	Scheme      string       `json:"scheme,omitempty" yaml:"scheme,omitempty"`
	HTTPHeaders []HTTPHeader `json:"httpHeaders,omitempty" yaml:"httpHeaders,omitempty"`
}

type HTTPHeader struct {
	Name  string `json:"name,omitempty" yaml:"name,omitempty"`
	Value string `json:"value,omitempty" yaml:"value,omitempty"`
}

type TCPSocketAction struct {
	Port int32 `json:"port,omitempty" yaml:"port,omitempty"`
}

type ExecAction struct {
	Command []string `json:"command,omitempty" yaml:"command,omitempty"`
}

type Lifecycle struct {
	PostStart *Handler `json:"postStart,omitempty" yaml:"postStart,omitempty"`
	PreStop   *Handler `json:"preStop,omitempty" yaml:"preStop,omitempty"`
}

type Handler struct {
	HTTPGet   *HTTPGetAction   `json:"httpGet,omitempty" yaml:"httpGet,omitempty"`
	TCPSocket *TCPSocketAction `json:"tcpSocket,omitempty" yaml:"tcpSocket,omitempty"`
	Exec      *ExecAction      `json:"exec,omitempty" yaml:"exec,omitempty"`
}

type ContainerSecurityContext struct {
	RunAsUser                *int64        `json:"runAsUser,omitempty" yaml:"runAsUser,omitempty"`
	RunAsGroup               *int64        `json:"runAsGroup,omitempty" yaml:"runAsGroup,omitempty"`
	RunAsNonRoot             *bool         `json:"runAsNonRoot,omitempty" yaml:"runAsNonRoot,omitempty"`
	ReadOnlyRootFilesystem   *bool         `json:"readOnlyRootFilesystem,omitempty" yaml:"readOnlyRootFilesystem,omitempty"`
	AllowPrivilegeEscalation *bool         `json:"allowPrivilegeEscalation,omitempty" yaml:"allowPrivilegeEscalation,omitempty"`
	Capabilities             *Capabilities `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
}

type Capabilities struct {
	Add  []string `json:"add,omitempty" yaml:"add,omitempty"`
	Drop []string `json:"drop,omitempty" yaml:"drop,omitempty"`
}

type PodSecurityContext struct {
	RunAsUser          *int64  `json:"runAsUser,omitempty" yaml:"runAsUser,omitempty"`
	RunAsGroup         *int64  `json:"runAsGroup,omitempty" yaml:"runAsGroup,omitempty"`
	RunAsNonRoot       *bool   `json:"runAsNonRoot,omitempty" yaml:"runAsNonRoot,omitempty"`
	FSGroup            *int64  `json:"fsGroup,omitempty" yaml:"fsGroup,omitempty"`
	SupplementalGroups []int64 `json:"supplementalGroups,omitempty" yaml:"supplementalGroups,omitempty"`
}

type ServiceSpec struct {
	Enabled                  bool              `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Type                     string            `json:"type,omitempty" yaml:"type,omitempty"`
	Ports                    []ServicePort     `json:"ports,omitempty" yaml:"ports,omitempty"`
	Annotations              map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	Labels                   map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	ClusterIP                string            `json:"clusterIP,omitempty" yaml:"clusterIP,omitempty"`
	Headless                 bool              `json:"headless,omitempty" yaml:"headless,omitempty"`
	SessionAffinity          string            `json:"sessionAffinity,omitempty" yaml:"sessionAffinity,omitempty"`
	ExternalTrafficPolicy    string            `json:"externalTrafficPolicy,omitempty" yaml:"externalTrafficPolicy,omitempty"`
	LoadBalancerIP           string            `json:"loadBalancerIP,omitempty" yaml:"loadBalancerIP,omitempty"`
	LoadBalancerSourceRanges []string          `json:"loadBalancerSourceRanges,omitempty" yaml:"loadBalancerSourceRanges,omitempty"`
}

type ServicePort struct {
	Name       string `json:"name,omitempty" yaml:"name,omitempty"`
	Port       int32  `json:"port,omitempty" yaml:"port,omitempty"`
	TargetPort int32  `json:"targetPort,omitempty" yaml:"targetPort,omitempty"`
	Protocol   string `json:"protocol,omitempty" yaml:"protocol,omitempty"`
}

type IngressSpec struct {
	Enabled     bool              `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	ClassName   string            `json:"className,omitempty" yaml:"className,omitempty"`
	Host        string            `json:"host,omitempty" yaml:"host,omitempty"`
	Paths       []IngressPath     `json:"paths,omitempty" yaml:"paths,omitempty"`
	TLS         []IngressTLS      `json:"tls,omitempty" yaml:"tls,omitempty"`
	Labels      map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
}

type IngressPath struct {
	Path        string `json:"path,omitempty" yaml:"path,omitempty"`
	PathType    string `json:"pathType,omitempty" yaml:"pathType,omitempty"`
	ServicePort int32  `json:"servicePort,omitempty" yaml:"servicePort,omitempty"`
}

type IngressTLS struct {
	Hosts      []string `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	SecretName string   `json:"secretName,omitempty" yaml:"secretName,omitempty"`
}

type KeyValueSpec struct {
	Name string            `json:"name,omitempty" yaml:"name,omitempty"`
	Data map[string]string `json:"data,omitempty" yaml:"data,omitempty"`
}

type SecretSpec struct {
	Name string            `json:"name,omitempty" yaml:"name,omitempty"`
	Type string            `json:"type,omitempty" yaml:"type,omitempty"`
	Data map[string]string `json:"data,omitempty" yaml:"data,omitempty"`
}

type RBACSpec struct {
	Enabled            bool         `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	ServiceAccountName string       `json:"serviceAccountName,omitempty" yaml:"serviceAccountName,omitempty"`
	ClusterRole        bool         `json:"clusterRole,omitempty" yaml:"clusterRole,omitempty"`
	Rules              []PolicyRule `json:"rules,omitempty" yaml:"rules,omitempty"`
}

type PolicyRule struct {
	APIGroups []string `json:"apiGroups,omitempty" yaml:"apiGroups,omitempty"`
	Resources []string `json:"resources,omitempty" yaml:"resources,omitempty"`
	Verbs     []string `json:"verbs,omitempty" yaml:"verbs,omitempty"`
}

type DeploymentSpec struct {
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Strategy             map[string]interface{} `json:"strategy,omitempty" yaml:"strategy,omitempty"`
	MinReadySeconds      *int32                 `json:"minReadySeconds,omitempty" yaml:"minReadySeconds,omitempty"`
	RevisionHistoryLimit *int32                 `json:"revisionHistoryLimit,omitempty" yaml:"revisionHistoryLimit,omitempty"`
}

type StatefulSetSpec struct {
	PodManagementPolicy string `json:"podManagementPolicy,omitempty" yaml:"podManagementPolicy,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	UpdateStrategy       map[string]interface{}      `json:"updateStrategy,omitempty" yaml:"updateStrategy,omitempty"`
	VolumeClaimTemplates []PersistentVolumeClaimSpec `json:"volumeClaimTemplates,omitempty" yaml:"volumeClaimTemplates,omitempty"`
}

type JobSpec struct {
	Parallelism             *int32 `json:"parallelism,omitempty" yaml:"parallelism,omitempty"`
	Completions             *int32 `json:"completions,omitempty" yaml:"completions,omitempty"`
	BackoffLimit            *int32 `json:"backoffLimit,omitempty" yaml:"backoffLimit,omitempty"`
	ActiveDeadlineSeconds   *int64 `json:"activeDeadlineSeconds,omitempty" yaml:"activeDeadlineSeconds,omitempty"`
	TTLSecondsAfterFinished *int32 `json:"ttlSecondsAfterFinished,omitempty" yaml:"ttlSecondsAfterFinished,omitempty"`
}

type CronJobSpec struct {
	Schedule                   string  `json:"schedule,omitempty" yaml:"schedule,omitempty"`
	TimeZone                   string  `json:"timeZone,omitempty" yaml:"timeZone,omitempty"`
	ConcurrencyPolicy          string  `json:"concurrencyPolicy,omitempty" yaml:"concurrencyPolicy,omitempty"`
	Suspend                    *bool   `json:"suspend,omitempty" yaml:"suspend,omitempty"`
	SuccessfulJobsHistoryLimit *int32  `json:"successfulJobsHistoryLimit,omitempty" yaml:"successfulJobsHistoryLimit,omitempty"`
	FailedJobsHistoryLimit     *int32  `json:"failedJobsHistoryLimit,omitempty" yaml:"failedJobsHistoryLimit,omitempty"`
	StartingDeadlineSeconds    *int64  `json:"startingDeadlineSeconds,omitempty" yaml:"startingDeadlineSeconds,omitempty"`
	Job                        JobSpec `json:"job,omitempty" yaml:"job,omitempty"`
}

// ScaledObjectSpec scales the Deployment with KEDA, for example on queue depth.
// KEDA owns the replica count and the HPA while this is on, so neither is
// rendered.
type ScaledObjectSpec struct {
	Enabled         bool           `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	MinReplicaCount *int32         `json:"minReplicaCount,omitempty" yaml:"minReplicaCount,omitempty"`
	MaxReplicaCount int32          `json:"maxReplicaCount,omitempty" yaml:"maxReplicaCount,omitempty"`
	PollingInterval *int32         `json:"pollingInterval,omitempty" yaml:"pollingInterval,omitempty"`
	CooldownPeriod  *int32         `json:"cooldownPeriod,omitempty" yaml:"cooldownPeriod,omitempty"`
	Triggers        []ScaleTrigger `json:"triggers,omitempty" yaml:"triggers,omitempty"`
}

// ScaleTrigger is one KEDA trigger. Secrets lists values KEDA reads from a
// Secret, so credentials stay out of the rendered manifests.
type ScaleTrigger struct {
	Type     string               `json:"type,omitempty" yaml:"type,omitempty"`
	Metadata map[string]string    `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Secrets  []ScaleTriggerSecret `json:"secrets,omitempty" yaml:"secrets,omitempty"`
}

type ScaleTriggerSecret struct {
	// Parameter is the name KEDA's trigger knows the value by, such as host.
	Parameter string `json:"parameter,omitempty" yaml:"parameter,omitempty"`
	Name      string `json:"name,omitempty" yaml:"name,omitempty"`
	Key       string `json:"key,omitempty" yaml:"key,omitempty"`
}

type HPASpec struct {
	Enabled                           bool   `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	MinReplicas                       *int32 `json:"minReplicas,omitempty" yaml:"minReplicas,omitempty"`
	MaxReplicas                       int32  `json:"maxReplicas,omitempty" yaml:"maxReplicas,omitempty"`
	TargetCPUUtilizationPercentage    *int32 `json:"targetCPUUtilizationPercentage,omitempty" yaml:"targetCPUUtilizationPercentage,omitempty"`
	TargetMemoryUtilizationPercentage *int32 `json:"targetMemoryUtilizationPercentage,omitempty" yaml:"targetMemoryUtilizationPercentage,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Metrics []map[string]interface{} `json:"metrics,omitempty" yaml:"metrics,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Behavior  map[string]interface{} `json:"behavior,omitempty" yaml:"behavior,omitempty"`
	TargetRef HPATargetRef           `json:"targetRef,omitempty" yaml:"targetRef,omitempty"`
}

type HPATargetRef struct {
	APIVersion string `json:"apiVersion,omitempty" yaml:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty" yaml:"kind,omitempty"`
	Name       string `json:"name,omitempty" yaml:"name,omitempty"`
}

type PDBSpec struct {
	Enabled        bool   `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	MinAvailable   string `json:"minAvailable,omitempty" yaml:"minAvailable,omitempty"`
	MaxUnavailable string `json:"maxUnavailable,omitempty" yaml:"maxUnavailable,omitempty"`
}

type PersistentVolumeClaimSpec struct {
	Name             string       `json:"name,omitempty" yaml:"name,omitempty"`
	AccessModes      []string     `json:"accessModes,omitempty" yaml:"accessModes,omitempty"`
	StorageClassName string       `json:"storageClassName,omitempty" yaml:"storageClassName,omitempty"`
	VolumeMode       string       `json:"volumeMode,omitempty" yaml:"volumeMode,omitempty"`
	Resources        ResourceList `json:"resources,omitempty" yaml:"resources,omitempty"`
}

type TopologySpreadConstraint struct {
	MaxSkew           int32             `json:"maxSkew,omitempty" yaml:"maxSkew,omitempty"`
	TopologyKey       string            `json:"topologyKey,omitempty" yaml:"topologyKey,omitempty"`
	WhenUnsatisfiable string            `json:"whenUnsatisfiable,omitempty" yaml:"whenUnsatisfiable,omitempty"`
	LabelSelector     map[string]string `json:"labelSelector,omitempty" yaml:"labelSelector,omitempty"`
}

type Toleration struct {
	Key               string `json:"key,omitempty" yaml:"key,omitempty"`
	Operator          string `json:"operator,omitempty" yaml:"operator,omitempty"`
	Value             string `json:"value,omitempty" yaml:"value,omitempty"`
	Effect            string `json:"effect,omitempty" yaml:"effect,omitempty"`
	TolerationSeconds *int64 `json:"tolerationSeconds,omitempty" yaml:"tolerationSeconds,omitempty"`
}

type NetworkPolicySpec struct {
	Enabled                     bool                       `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	PodSelector                 map[string]string          `json:"podSelector,omitempty" yaml:"podSelector,omitempty"`
	PodSelectorMatchExpressions []LabelSelectorRequirement `json:"podSelectorMatchExpressions,omitempty" yaml:"podSelectorMatchExpressions,omitempty"`
	PolicyTypes                 []string                   `json:"policyTypes,omitempty" yaml:"policyTypes,omitempty"`
	Ingress                     []NetworkPolicyRule        `json:"ingress,omitempty" yaml:"ingress,omitempty"`
	Egress                      []NetworkPolicyRule        `json:"egress,omitempty" yaml:"egress,omitempty"`
}

type NetworkPolicyRule struct {
	From  []NetworkPolicyPeer `json:"from,omitempty" yaml:"from,omitempty"`
	To    []NetworkPolicyPeer `json:"to,omitempty" yaml:"to,omitempty"`
	Ports []NetworkPolicyPort `json:"ports,omitempty" yaml:"ports,omitempty"`
}

type NetworkPolicyPeer struct {
	PodSelector                       map[string]string          `json:"podSelector,omitempty" yaml:"podSelector,omitempty"`
	PodSelectorMatchExpressions       []LabelSelectorRequirement `json:"podSelectorMatchExpressions,omitempty" yaml:"podSelectorMatchExpressions,omitempty"`
	NamespaceSelector                 map[string]string          `json:"namespaceSelector,omitempty" yaml:"namespaceSelector,omitempty"`
	NamespaceSelectorMatchExpressions []LabelSelectorRequirement `json:"namespaceSelectorMatchExpressions,omitempty" yaml:"namespaceSelectorMatchExpressions,omitempty"`
	IPBlock                           *IPBlock                   `json:"ipBlock,omitempty" yaml:"ipBlock,omitempty"`
}

type IPBlock struct {
	CIDR   string   `json:"cidr,omitempty" yaml:"cidr,omitempty"`
	Except []string `json:"except,omitempty" yaml:"except,omitempty"`
}

type NetworkPolicyPort struct {
	Protocol string `json:"protocol,omitempty" yaml:"protocol,omitempty"`
	Port     int32  `json:"port,omitempty" yaml:"port,omitempty"`
}

type ServiceMonitorSpec struct {
	Enabled           bool                     `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Labels            map[string]string        `json:"labels,omitempty" yaml:"labels,omitempty"`
	Annotations       map[string]string        `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	Selector          map[string]string        `json:"selector,omitempty" yaml:"selector,omitempty"`
	NamespaceSelector NamespaceSelectorSpec    `json:"namespaceSelector,omitempty" yaml:"namespaceSelector,omitempty"`
	Endpoints         []ServiceMonitorEndpoint `json:"endpoints,omitempty" yaml:"endpoints,omitempty"`
}

type NamespaceSelectorSpec struct {
	Any        bool     `json:"any,omitempty" yaml:"any,omitempty"`
	MatchNames []string `json:"matchNames,omitempty" yaml:"matchNames,omitempty"`
}

type ServiceMonitorEndpoint struct {
	Port            string                   `json:"port,omitempty" yaml:"port,omitempty"`
	TargetPort      int32                    `json:"targetPort,omitempty" yaml:"targetPort,omitempty"`
	Path            string                   `json:"path,omitempty" yaml:"path,omitempty"`
	Interval        string                   `json:"interval,omitempty" yaml:"interval,omitempty"`
	ScrapeTimeout   string                   `json:"scrapeTimeout,omitempty" yaml:"scrapeTimeout,omitempty"`
	Scheme          string                   `json:"scheme,omitempty" yaml:"scheme,omitempty"`
	HonorLabels     *bool                    `json:"honorLabels,omitempty" yaml:"honorLabels,omitempty"`
	BearerTokenFile string                   `json:"bearerTokenFile,omitempty" yaml:"bearerTokenFile,omitempty"`
	BasicAuth       *BasicAuthSpec           `json:"basicAuth,omitempty" yaml:"basicAuth,omitempty"`
	TLSConfig       *ServiceMonitorTLSConfig `json:"tlsConfig,omitempty" yaml:"tlsConfig,omitempty"`
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Relabelings []map[string]interface{} `json:"relabelings,omitempty" yaml:"relabelings,omitempty"`
}

type BasicAuthSpec struct {
	Username *KeyRef `json:"username,omitempty" yaml:"username,omitempty"`
	Password *KeyRef `json:"password,omitempty" yaml:"password,omitempty"`
}

type ServiceMonitorTLSConfig struct {
	CAFile             string `json:"caFile,omitempty" yaml:"caFile,omitempty"`
	CertFile           string `json:"certFile,omitempty" yaml:"certFile,omitempty"`
	KeyFile            string `json:"keyFile,omitempty" yaml:"keyFile,omitempty"`
	ServerName         string `json:"serverName,omitempty" yaml:"serverName,omitempty"`
	InsecureSkipVerify *bool  `json:"insecureSkipVerify,omitempty" yaml:"insecureSkipVerify,omitempty"`
}

type LabelSelectorRequirement struct {
	Key      string   `json:"key,omitempty" yaml:"key,omitempty"`
	Operator string   `json:"operator,omitempty" yaml:"operator,omitempty"`
	Values   []string `json:"values,omitempty" yaml:"values,omitempty"`
}
