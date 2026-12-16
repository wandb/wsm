package kubectl

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/homedir"
)

var (
	config      *rest.Config
	clientset   *kubernetes.Clientset
	dynamicHost *dynamic.DynamicClient
	mapper      meta.RESTMapper
	kubeContext string
	initErr     error

	// lifecycleMu serialises every read and mutation of the package-global client
	// state above. It replaces the sync.Once pair this used to rely on: ResetClients
	// reassigned those Onces (`once = sync.Once{}`) to force re-initialisation, which
	// swaps a Once's internal mutex out from under any goroutine currently inside
	// once.Do — a data race that aborts the process with "sync: unlock of unlocked
	// mutex". Callers legitimately reset clients (a kubeconfig switch) while other
	// requests are using them, so the lifecycle has to be guarded, not merely
	// once-guarded.
	lifecycleMu sync.Mutex
	configInit  bool
	mapperInit  bool
)

// clientInitErr reports why the k8s clients are unavailable, preferring the captured kubeconfig error
// over a bare os.ErrNotExist so callers surface something actionable (e.g. an unknown context).
func clientInitErr() error {
	if initErr != nil {
		return initErr
	}
	return os.ErrNotExist
}

func SetContext(ctx string) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	kubeContext = ctx
	// A context switch invalidates the cached clients; resetting here keeps
	// SetContext+ResetClients atomic for callers that do both.
	resetClientsLocked()
}

func GetContext() string {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	return kubeContext
}

// ResetClients resets the cached k8s clients so the next call re-initializes
// with the current kubeContext. SetContext performs this reset atomically too.
func ResetClients() {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	resetClientsLocked()
}

// resetClientsLocked is the body of ResetClients. Callers must hold lifecycleMu.
func resetClientsLocked() {
	config = nil
	clientset = nil
	dynamicHost = nil
	mapper = nil
	initErr = nil
	configInit = false
	mapperInit = false
}

// initMapperLocked builds the discovery REST mapper once per client generation.
// Callers must hold lifecycleMu.
func initMapperLocked() {
	if mapperInit {
		return
	}
	mapperInit = true
	if clientset != nil {
		gr, err := restmapper.GetAPIGroupResources(clientset.Discovery())
		if err != nil {
			return
		}
		mapper = restmapper.NewDiscoveryRESTMapper(gr)
	}
}

func kubeconfigLoadingRules() *clientcmd.ClientConfigLoadingRules {
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		home := homedir.HomeDir()
		if home != "" {
			kubeconfig = filepath.Join(home, ".kube", "config")
		}
	}

	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	loadingRules.ExplicitPath = kubeconfig
	return loadingRules
}

// LoadKubeconfig reads the same file WSM uses for deployment, without creating
// clients or falling back to in-cluster credentials.
func LoadKubeconfig() (*clientcmdapi.Config, error) {
	rules := kubeconfigLoadingRules()
	rules.MigrationRules = nil
	cfg, err := rules.Load()
	if os.IsNotExist(err) {
		return clientcmdapi.NewConfig(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read kubeconfig: %w", err)
	}
	return cfg, nil
}

// initConfigLocked builds the clients once per generation. Callers must hold
// lifecycleMu.
func initConfigLocked() {
	if configInit {
		return
	}
	configInit = true
	loadingRules := kubeconfigLoadingRules()
	configOverrides := &clientcmd.ConfigOverrides{}
	if kubeContext != "" {
		configOverrides.CurrentContext = kubeContext
	}

	var err error
	config, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, configOverrides).ClientConfig()
	if err != nil {
		// fallback to in-cluster config; if that also fails, keep the kubeconfig error (more actionable).
		var inClusterErr error
		config, inClusterErr = rest.InClusterConfig()
		if inClusterErr != nil {
			if kubeContext != "" {
				initErr = fmt.Errorf("failed to load kubeconfig for context %q: %w", kubeContext, err)
			} else {
				initErr = fmt.Errorf("failed to load kubeconfig: %w", err)
			}
			config = nil
			return
		}
	}

	clientset, _ = kubernetes.NewForConfig(config)
	dynamicHost, _ = dynamic.NewForConfig(config)

	initMapperLocked()
}

func GetConfig() (*rest.Config, error) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	initConfigLocked()
	if config == nil {
		return nil, clientInitErr()
	}
	return config, nil
}

func GetDynamicClientset() (*rest.Config, *dynamic.DynamicClient, error) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	initConfigLocked()
	if config == nil || dynamicHost == nil {
		return nil, nil, clientInitErr()
	}
	return config, dynamicHost, nil
}

func GetClientset() (*rest.Config, *kubernetes.Clientset, error) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	initConfigLocked()
	if config == nil || clientset == nil {
		return nil, nil, clientInitErr()
	}
	return config, clientset, nil
}

func GetRESTMapper() (meta.RESTMapper, error) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	initConfigLocked()
	initMapperLocked()
	if mapper == nil {
		return nil, os.ErrNotExist
	}
	return mapper, nil
}

func RefreshRESTMapper() (meta.RESTMapper, error) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	initConfigLocked()
	if clientset != nil {
		gr, err := restmapper.GetAPIGroupResources(clientset.Discovery())
		if err != nil {
			return nil, err
		}
		mapper = restmapper.NewDiscoveryRESTMapper(gr)
	}
	if mapper == nil {
		return nil, os.ErrNotExist
	}
	return mapper, nil
}

func IsConnectedToCluster() bool {
	_, _, err := GetClientset()
	return err == nil
}

func ApplyYAML(ctx context.Context, yamlContent []byte) error {
	return applyYAML(ctx, yamlContent, false)
}

// ApplyYAMLForce is ApplyYAML, but takes over fields another manager owns.
func ApplyYAMLForce(ctx context.Context, yamlContent []byte) error {
	return applyYAML(ctx, yamlContent, true)
}

func applyYAML(ctx context.Context, yamlContent []byte, force bool) error {
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(yamlContent), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("failed to decode manifest: %w", err)
		}

		if len(obj.Object) == 0 {
			continue
		}

		if err := applyUnstructured(ctx, obj, force); err != nil {
			return err
		}
	}

	return nil
}

func PatchDeployment(ctx context.Context, name, namespace string, patchType types.PatchType, patch []byte) error {
	_, cs, err := GetClientset()
	if err != nil {
		return err
	}

	_, err = cs.AppsV1().Deployments(namespace).Patch(ctx, name, patchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("failed to patch deployment %s/%s: %w", namespace, name, err)
	}
	return nil
}

func DeleteYAML(ctx context.Context, yamlContent []byte) error {
	_, dyn, err := GetDynamicClientset()
	if err != nil {
		return err
	}

	mapper, err := GetRESTMapper()
	if err != nil {
		return err
	}

	var objects []*unstructured.Unstructured
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(yamlContent), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("failed to decode manifest: %w", err)
		}

		if len(obj.Object) == 0 {
			continue
		}
		objects = append(objects, obj)
	}

	// Delete in reverse order
	for i := len(objects) - 1; i >= 0; i-- {
		obj := objects[i]
		gvk := obj.GroupVersionKind()
		mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			// If mapping fails, just skip (might have been deleted already)
			continue
		}

		var dr dynamic.ResourceInterface
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			dr = dyn.Resource(mapping.Resource).Namespace(obj.GetNamespace())
		} else {
			dr = dyn.Resource(mapping.Resource)
		}

		err = dr.Delete(ctx, obj.GetName(), metav1.DeleteOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("failed to delete object %s %s/%s: %w", gvk, obj.GetNamespace(), obj.GetName(), err)
		}
	}

	return nil
}

func ApplyUnstructured(ctx context.Context, obj *unstructured.Unstructured) error {
	return applyUnstructured(ctx, obj, false)
}

func applyUnstructured(ctx context.Context, obj *unstructured.Unstructured, force bool) error {
	_, dyn, err := GetDynamicClientset()
	if err != nil {
		return err
	}

	mapper, err := GetRESTMapper()
	if err != nil {
		return err
	}

	gvk := obj.GroupVersionKind()
	mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		// If mapping fails, try refreshing the mapper as CRDs might have been just installed
		if refreshedMapper, refreshErr := RefreshRESTMapper(); refreshErr == nil {
			mapping, err = refreshedMapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		}

		if err != nil {
			return fmt.Errorf("failed to get mapping for %s: %w", gvk, err)
		}
	}

	var dr dynamic.ResourceInterface
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		dr = dyn.Resource(mapping.Resource).Namespace(obj.GetNamespace())
	} else {
		dr = dyn.Resource(mapping.Resource)
	}

	data, err := obj.MarshalJSON()
	if err != nil {
		return err
	}

	_, err = dr.Patch(ctx, obj.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{
		FieldManager: "wsm",
		Force:        &force,
	})
	if err != nil {
		return fmt.Errorf("failed to apply object %s %s/%s: %w", gvk, obj.GetNamespace(), obj.GetName(), err)
	}

	return nil
}

func ApplyCertificate(ctx context.Context, cert *certmanagerv1.Certificate) error {
	cert.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "cert-manager.io",
		Version: "v1",
		Kind:    "Certificate",
	})
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(cert)
	if err != nil {
		return err
	}
	return ApplyUnstructured(ctx, &unstructured.Unstructured{Object: data})
}

func ApplyIssuer(ctx context.Context, issuer *certmanagerv1.Issuer) error {
	issuer.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "cert-manager.io",
		Version: "v1",
		Kind:    "Issuer",
	})
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(issuer)
	if err != nil {
		return err
	}
	return ApplyUnstructured(ctx, &unstructured.Unstructured{Object: data})
}

func ApplyClusterIssuer(ctx context.Context, issuer *certmanagerv1.ClusterIssuer) error {
	issuer.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "cert-manager.io",
		Version: "v1",
		Kind:    "ClusterIssuer",
	})
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(issuer)
	if err != nil {
		return err
	}
	return ApplyUnstructured(ctx, &unstructured.Unstructured{Object: data})
}

func ApplyIngressClass(ctx context.Context, ingressClass networkingv1.IngressClass) error {
	ingressClass.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "networking.k8s.io",
		Version: "v1",
		Kind:    "IngressClass",
	})
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&ingressClass)
	if err != nil {
		return err
	}
	return ApplyUnstructured(ctx, &unstructured.Unstructured{Object: data})
}

func ApplyStorageClass(ctx context.Context, storageClass *storagev1.StorageClass) error {
	storageClass.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "storage.k8s.io",
		Version: "v1",
		Kind:    "StorageClass",
	})
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(storageClass)
	if err != nil {
		return err
	}
	return ApplyUnstructured(ctx, &unstructured.Unstructured{Object: data})
}
