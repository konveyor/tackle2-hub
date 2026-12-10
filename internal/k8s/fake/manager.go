package fake

import (
	"context"
	"net/http"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/conversion"
)

// Manager is a no-op manager for testing/disconnected mode.
// It implements the manager.Manager interface but does nothing.
type Manager struct {
	client client.Client
}

// NewManager creates a new fake manager with the given client.
func NewManager(client client.Client) *Manager {
	return &Manager{
		client: client,
	}
}

// GetClient returns the client.
func (m *Manager) GetClient() (c client.Client) {
	c = m.client
	return
}

// GetAPIReader returns the client (same as GetClient for fake).
func (m *Manager) GetAPIReader() (r client.Reader) {
	r = m.client
	return
}

// Start blocks until the context is canceled (like a real manager).
func (m *Manager) Start(ctx context.Context) (err error) {
	<-ctx.Done()
	return
}

func (m *Manager) GetConfig() (cfg *rest.Config) {
	return
}

// GetScheme returns the (global) scheme, as the real manager does by default.
// Handlers resolve owner types using the scheme when they are built.
func (m *Manager) GetScheme() (s *runtime.Scheme) {
	s = scheme.Scheme
	return
}

// GetRESTMapper returns an empty mapper. The fake manager delivers no events
// so nothing is mapped, but a nil mapper would be dereferenced if one were.
func (m *Manager) GetRESTMapper() (mapper meta.RESTMapper) {
	mapper = meta.NewDefaultRESTMapper(nil)
	return
}

func (m *Manager) GetCache() (c cache.Cache) {
	return
}

func (m *Manager) GetHTTPClient() (c *http.Client) {
	return
}

func (m *Manager) GetEventRecorderFor(name string) (recorder record.EventRecorder) {
	return
}

func (m *Manager) GetEventRecorder(name string) (recorder events.EventRecorder) {
	return
}

func (m *Manager) GetFieldIndexer() (indexer client.FieldIndexer) {
	return
}

func (m *Manager) Add(manager.Runnable) (err error) {
	return
}

func (m *Manager) Elected() (ch <-chan struct{}) {
	closed := make(chan struct{})
	close(closed)
	ch = closed
	return
}

func (m *Manager) AddMetricsServerExtraHandler(path string, handler http.Handler) (err error) {
	return
}

func (m *Manager) AddHealthzCheck(name string, check healthz.Checker) (err error) {
	return
}

func (m *Manager) AddReadyzCheck(name string, check healthz.Checker) (err error) {
	return
}

func (m *Manager) GetWebhookServer() (server webhook.Server) {
	return
}

func (m *Manager) GetLogger() (log logr.Logger) {
	log = logr.Discard()
	return
}

func (m *Manager) GetControllerOptions() (spec config.Controller) {
	return
}

func (m *Manager) GetConverterRegistry() (registry conversion.Registry) {
	return
}
