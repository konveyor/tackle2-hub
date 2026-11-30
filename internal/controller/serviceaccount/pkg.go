package serviceaccount

import (
	"context"
	"errors"
	"strings"

	"github.com/go-logr/logr"
	"github.com/google/uuid"
	liberr "github.com/jortel/go-utils/error"
	logr2 "github.com/jortel/go-utils/logr"
	"github.com/konveyor/tackle2-hub/internal/auth"
	hubk8s "github.com/konveyor/tackle2-hub/internal/k8s"
	crd "github.com/konveyor/tackle2-hub/internal/k8s/api/tackle/v1alpha1"
	"github.com/konveyor/tackle2-hub/internal/model"
	"github.com/konveyor/tackle2-hub/shared/settings"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/storage/names"
	"k8s.io/client-go/tools/record"
	k8s "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	Name = "serviceAccount"
	// Kind is the CR kind. Used to build the Secret owner reference.
	Kind = "ServiceAccount"
)

// Secret labels.
const (
	AppLabel  = "app"
	RoleLabel = "role"
)

var (
	Log      = logr2.WithName(Name)
	Settings = &settings.Settings
)

type ServiceAccount = crd.ServiceAccount

// Add the controller.
func Add(mgr manager.Manager, db *gorm.DB) (err error) {
	direct, err := hubk8s.NewClient()
	if err != nil {
		return
	}
	reconciler := &Reconciler{
		Client: mgr.GetClient(),
		Direct: direct,
		Log:    Log,
		DB:     db,
	}
	cnt, err := controller.New(
		Name,
		mgr,
		controller.Options{
			Reconciler: reconciler,
		})
	if err != nil {
		Log.Error(err, "")
		return
	}
	err = cnt.Watch(
		source.Kind(
			mgr.GetCache(),
			&ServiceAccount{},
			&handler.TypedEnqueueRequestForObject[*ServiceAccount]{}))
	if err != nil {
		Log.Error(err, "")
		return
	}

	return
}

// Reconciler reconciles serviceAccount CRs.
type Reconciler struct {
	record.EventRecorder
	k8s.Client
	// Direct is an uncached client used for Secret resources.
	// The cached (manager) client would create an informer caching
	// every Secret in the namespace.
	Direct k8s.Client
	DB     *gorm.DB
	Log    logr.Logger
}

// Reconcile a ServiceAccount CR.
// Note: Must not be a pointer receiver to ensure that the
// logger and other state is not shared.
func (r Reconciler) Reconcile(ctx context.Context, request reconcile.Request) (result reconcile.Result, err error) {
	r.Log = logr2.WithName(
		names.SimpleNameGenerator.GenerateName(Name+"|"),
		"serviceAccount",
		request)

	// Fetch the CR.
	serviceAccount := &ServiceAccount{}
	err = r.Get(context.TODO(), request.NamespacedName, serviceAccount)
	if err != nil {
		if k8serr.IsNotFound(err) {
			// The error is returned (not discarded) so that a failed
			// delete is retried rather than silently dropped.
			err = r.deleted(request.Name)
		}
		return
	}
	reported := serviceAccount.Status
	// Changed.
	if !serviceAccount.Reconciled() {
		err = r.changed(serviceAccount)
		if err != nil {
			return
		}
	}
	// Token.
	// Reconciled on every pass (not gated by generation) so that a
	// deleted Secret is restored when the hub is restarted.
	err = r.token(serviceAccount)
	if err != nil {
		return
	}
	// Ready condition.
	ready := r.ready(serviceAccount)
	serviceAccount.Status.Conditions = nil
	serviceAccount.Status.ObservedGeneration = serviceAccount.Generation
	serviceAccount.Status.Conditions = append(
		serviceAccount.Status.Conditions,
		ready)
	// Apply changes.
	// Updating the status re-triggers the watch. Updating only when
	// changed ensures the reconcile converges.
	if r.statusChanged(&reported, &serviceAccount.Status) {
		err = r.Status().Update(context.TODO(), serviceAccount)
		if err != nil {
			return
		}
	}

	return
}

// ready returns the ready condition.
func (r *Reconciler) ready(serviceAccount *ServiceAccount) (ready v1.Condition) {
	ready = crd.Ready
	ready.LastTransitionTime = v1.Now()
	ready.ObservedGeneration = serviceAccount.Status.ObservedGeneration
	err := make([]string, 0)
	for i := range serviceAccount.Status.Conditions {
		cnd := &serviceAccount.Status.Conditions[i]
		if cnd.Type == crd.ValidationError {
			err = append(err, cnd.Message)
		}
	}
	if len(err) == 0 {
		ready.Status = v1.ConditionTrue
		ready.Reason = crd.Validated
		ready.Message = strings.Join(err, ";")
	} else {
		ready.Status = v1.ConditionFalse
		ready.Reason = crd.ValidationError
	}
	return
}

// statusChanged returns true when the status has (materially) changed.
// The condition LastTransitionTime is rebuilt on every pass and ignored.
func (r *Reconciler) statusChanged(reported, wanted *crd.ServiceAccountStatus) (b bool) {
	if reported.ObservedGeneration != wanted.ObservedGeneration ||
		reported.TokenID != wanted.TokenID ||
		reported.TokenSecret != wanted.TokenSecret ||
		len(reported.Conditions) != len(wanted.Conditions) {
		b = true
		return
	}
	for i := range reported.Conditions {
		a := &reported.Conditions[i]
		b2 := &wanted.Conditions[i]
		if a.Type != b2.Type ||
			a.Status != b2.Status ||
			a.Reason != b2.Reason ||
			a.Message != b2.Message {
			b = true
			return
		}
	}
	return
}

// changed a serviceAccount has been created/updated.
func (r *Reconciler) changed(p *ServiceAccount) (err error) {
	Log.Info(
		"Service account added/changed.",
		"name",
		p.Name)
	m, err := r.resolve(p)
	if err != nil || m == nil {
		return
	}
	m.Description = p.Spec.Description
	err = r.DB.Omit(clause.Associations).Save(m).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	roles, err := r.roles(p)
	if err != nil {
		return
	}
	err = r.DB.Model(m).Association("Roles").Replace(roles)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	m.Roles = roles
	auth.Idp().Cache().SaSaved(m)
	return
}

// deleted a serviceAccount has been deleted.
// The (CR) object is gone so the service account is matched by name.
// Service accounts outside of the range reserved for those declared
// by CR are not deleted. Without this, a CR named for a service
// account seeded by the hub would delete it (and its tokens) on removal.
func (r *Reconciler) deleted(name string) (err error) {
	m := &model.ServiceAccount{}
	err = r.DB.First(m, "Name = ?", name).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			err = nil
		} else {
			err = liberr.Wrap(err)
		}
		return
	}
	if !r.ranged(m.ID) {
		Log.Info(
			"WARNING: service account not declared by CR. not deleted.",
			"name",
			name,
			"id",
			m.ID)
		return
	}
	err = r.DB.Delete(m).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	auth.Idp().Cache().SaDeleted(m.ID)
	Log.Info(
		"Service account deleted.",
		"name",
		name,
		"id",
		m.ID)
	return
}

// ranged returns true when the id is within the range reserved
// for service accounts declared by CR.
func (r *Reconciler) ranged(id uint) (b bool) {
	b = id >= auth.FirstSaResourceId && id < auth.LastId
	return
}

// resolve returns the (model) service account declared by the CR.
// The service account is created as needed. Returns nil when the id
// is not within the range reserved for service accounts declared by
// CR or when the id or name is already in use by another.
func (r *Reconciler) resolve(p *ServiceAccount) (m *model.ServiceAccount, err error) {
	spec := &p.Spec
	if !r.ranged(spec.ID) {
		r.discarded(p, "id not within the reserved range")
		return
	}
	found := &model.ServiceAccount{}
	err = r.DB.First(found, spec.ID).Error
	switch {
	case err == nil:
		if found.Name != p.Name {
			r.discarded(p, "id already in use")
			return
		}
		m = found
		return
	case errors.Is(err, gorm.ErrRecordNotFound):
		err = nil
	default:
		err = liberr.Wrap(err)
		return
	}
	err = r.DB.First(found, "Name = ?", p.Name).Error
	switch {
	case err == nil:
		r.discarded(p, "name already in use")
		return
	case errors.Is(err, gorm.ErrRecordNotFound):
		err = nil
	default:
		err = liberr.Wrap(err)
		return
	}
	created := &model.ServiceAccount{
		Description: spec.Description,
		Name:        p.Name,
		Subject:     uuid.New().String(),
	}
	created.ID = spec.ID
	err = r.DB.Omit(clause.Associations).Create(created).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	m = created
	return
}

// roles returns the (model) roles granted by the CR.
// Roles not found are reported and skipped.
func (r *Reconciler) roles(p *ServiceAccount) (roles []model.Role, err error) {
	roles = []model.Role{}
	for _, name := range p.Spec.Roles {
		m := model.Role{}
		fErr := r.DB.First(&m, "Name = ?", name).Error
		if fErr != nil {
			if errors.Is(fErr, gorm.ErrRecordNotFound) {
				Log.Info("Role not-found: " + name)
				continue
			}
			err = liberr.Wrap(fErr)
			return
		}
		roles = append(roles, m)
	}
	return
}

// discarded reports a CR that cannot be reconciled.
func (r *Reconciler) discarded(p *ServiceAccount, reason string) {
	Log.Info(
		"WARNING: service account (CR) discarded.",
		"name",
		p.Name,
		"id",
		p.Spec.ID,
		"reason",
		reason)
}

//
// Token
//

// token reconciles the (api-key) token and its Secret.
func (r *Reconciler) token(p *ServiceAccount) (err error) {
	declared := p.Spec.TokenSecret
	recorded := p.Status.TokenSecret
	switch {
	case declared == "" && recorded == "":
		return
	case declared == "":
		err = r.revoke(p)
	case recorded == "":
		err = r.grant(p)
	case recorded != declared:
		err = r.revoke(p)
		if err != nil {
			return
		}
		err = r.grant(p)
	default:
		granted, nErr := r.granted(p)
		if nErr != nil {
			err = nErr
			return
		}
		if !granted {
			err = r.revoke(p)
			if err != nil {
				return
			}
			err = r.grant(p)
		}
	}
	return
}

// granted returns true when the recorded token and its Secret both exist.
func (r *Reconciler) granted(p *ServiceAccount) (b bool, err error) {
	_, tErr := auth.Idp().Cache().FindTokenById(p.Status.TokenID)
	if tErr != nil {
		return
	}
	_, err = r.secret(p.Status.TokenSecret)
	if err != nil {
		if k8serr.IsNotFound(err) {
			err = nil
		}
		return
	}
	b = true
	return
}

// grant mints a token and creates the Secret containing it.
func (r *Reconciler) grant(p *ServiceAccount) (err error) {
	sa, err := r.subject(p)
	if err != nil || sa == nil {
		return
	}
	owned, err := r.owned(p)
	if err != nil || !owned {
		return
	}
	token, err := auth.Idp().NewToken(
		sa.Subject,
		0,
		func(m *auth.Token) {
			m.Description = Kind + "." + p.Name
		})
	if err != nil {
		return
	}
	secret := &core.Secret{
		ObjectMeta: v1.ObjectMeta{
			Namespace: Settings.Namespace,
			Name:      p.Spec.TokenSecret,
			Labels: map[string]string{
				AppLabel:  "tackle",
				RoleLabel: "serviceaccount",
			},
			OwnerReferences: []v1.OwnerReference{
				{
					APIVersion: crd.SchemeGroupVersion.String(),
					Kind:       Kind,
					Name:       p.Name,
					UID:        p.UID,
				},
			},
		},
		Data: map[string][]byte{
			settings.EnvHubToken: []byte(token.Secret),
		},
	}
	err = r.Direct.Create(context.TODO(), secret)
	if err != nil {
		_ = auth.Idp().Revoke(token.ID)
		err = liberr.Wrap(err)
		return
	}
	p.Status.TokenID = token.ID
	p.Status.TokenSecret = p.Spec.TokenSecret
	Log.Info(
		"Service account token granted.",
		"name",
		p.Name,
		"secret",
		p.Spec.TokenSecret)
	return
}

// revoke revokes the recorded token and deletes its Secret.
// Only the recorded token is revoked. Tokens created using the
// API are not managed by the CR and are left intact.
func (r *Reconciler) revoke(p *ServiceAccount) (err error) {
	if p.Status.TokenID > 0 {
		rErr := auth.Idp().Revoke(p.Status.TokenID)
		if rErr != nil {
			Log.Error(
				rErr,
				"Token revoke failed.",
				"id",
				p.Status.TokenID)
		}
	}
	if p.Status.TokenSecret != "" {
		secret, fErr := r.secret(p.Status.TokenSecret)
		switch {
		case fErr == nil:
			if r.ownedBy(secret, p) {
				err = r.Direct.Delete(context.TODO(), secret)
				if err != nil {
					err = liberr.Wrap(err)
					return
				}
			}
		case k8serr.IsNotFound(fErr):
		default:
			err = liberr.Wrap(fErr)
			return
		}
	}
	Log.Info(
		"Service account token revoked.",
		"name",
		p.Name,
		"secret",
		p.Status.TokenSecret)
	p.Status.TokenID = 0
	p.Status.TokenSecret = ""
	return
}

// subject returns the service account to be granted a token.
// Returns nil when the service account has not (yet) been reconciled.
// The id is matched to ensure that a token is never granted on a
// service account declared by another CR or seeded by the hub. Without
// this, a CR discarded for a duplicate name would be granted a token
// on the service account that owns the name.
func (r *Reconciler) subject(p *ServiceAccount) (m *auth.ServiceAccount, err error) {
	found, err := auth.Idp().Cache().FindSaByName(p.Name)
	if err != nil {
		if errors.Is(err, &auth.NotFound{}) {
			r.discarded(p, "service account not found")
			err = nil
		}
		return
	}
	if found.ID != p.Spec.ID {
		r.discarded(p, "id does not match the service account")
		return
	}
	m = found
	return
}

// owned returns true when the declared Secret may be (re)created.
// A Secret owned by another CR is reported and not replaced.
func (r *Reconciler) owned(p *ServiceAccount) (b bool, err error) {
	secret, err := r.secret(p.Spec.TokenSecret)
	switch {
	case err == nil:
		if !r.ownedBy(secret, p) {
			Log.Info(
				"WARNING: secret owned by another resource. not replaced.",
				"name",
				p.Spec.TokenSecret)
			return
		}
		err = r.Direct.Delete(context.TODO(), secret)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	case k8serr.IsNotFound(err):
		err = nil
	default:
		err = liberr.Wrap(err)
		return
	}
	b = true
	return
}

// ownedBy returns true when the Secret is owned by the CR.
func (r *Reconciler) ownedBy(secret *core.Secret, p *ServiceAccount) (b bool) {
	for _, ref := range secret.OwnerReferences {
		if ref.Kind == Kind && ref.Name == p.Name {
			b = true
			break
		}
	}
	return
}

// secret returns the Secret by name.
func (r *Reconciler) secret(name string) (secret *core.Secret, err error) {
	secret = &core.Secret{}
	err = r.Direct.Get(
		context.TODO(),
		k8s.ObjectKey{
			Namespace: Settings.Namespace,
			Name:      name,
		},
		secret)
	return
}
