package serviceaccount

import (
	"context"
	"errors"
	"strings"
	"time"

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
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

var (
	Log      = logr2.WithName(Name)
	Settings = &settings.Settings
)

const (
	Name = "serviceAccount"
	// Kind is the CR kind. Used to build the Secret owner reference.
	Kind = "ServiceAccount"
	// RequeueAfter is the delay before a CR is reconciled again. Changes made
	// using the API (token revoked, service account edited or deleted) and a
	// token that has expired and been reaped raise no event for the CR, so they
	// are repaired on the next pass. A deleted Secret is handled by the watch.
	RequeueAfter = 10 * time.Minute
	// ConflictRetry is the delay before reconciling again after the status
	// update conflicted with a newer version of the CR.
	ConflictRetry = time.Second
	// RegrantPercent is the percentage of the (configured) token lifespan
	// before expiration at which the token is granted again.
	RegrantPercent = 10
	// RegrantMax limits the time before expiration at which a token
	// is granted again. Larger than RequeueAfter so a regular pass does so
	// before the token expires.
	RegrantMax = time.Hour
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
	// Reconcile the owner when a token Secret is deleted or edited. Not
	// created: the Secret created by the reconcile would otherwise trigger
	// another pass reading the CR before the status update reaches the
	// cache. The reconcile never updates the Secret so edits are external.
	err = cnt.Watch(
		source.Kind(
			mgr.GetCache(),
			&core.Secret{},
			handler.TypedEnqueueRequestForOwner[*core.Secret](
				mgr.GetScheme(),
				mgr.GetRESTMapper(),
				&ServiceAccount{}),
			predicate.TypedFuncs[*core.Secret]{
				CreateFunc: func(event.TypedCreateEvent[*core.Secret]) bool {
					return false
				},
				GenericFunc: func(event.TypedGenericEvent[*core.Secret]) bool {
					return false
				},
			}))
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
	// errors are the (validation) reasons the CR could not be
	// reconciled. Reported using the Ready condition. Collected
	// per-reconcile: Reconcile has a value receiver.
	errors []string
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
	// Reconciled on every pass (not gated by generation) so that a
	// declaration rejected on an earlier pass is rejected again. The
	// generation is observed (and recorded) even when rejected, so
	// gating here would report ready on the next pass. The reconcile
	// is idempotent; it converges because the status is only updated
	// when changed.
	err = r.changed(serviceAccount)
	if err != nil {
		return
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
			if k8serr.IsConflict(err) {
				// The CR was read from a cache that has not caught up.
				// Not an error: the next pass reads the current version.
				err = nil
				result.RequeueAfter = ConflictRetry
			}
			return
		}
	}
	result.RequeueAfter = RequeueAfter

	return
}

// ready returns the ready condition.
// Reports the (validation) reasons collected during the reconcile.
// A CR that has been discarded, or whose Secret could not be created,
// is not ready. Reporting Ready=True would make a rejected CR
// indistinguishable from one successfully reconciled.
func (r *Reconciler) ready(serviceAccount *ServiceAccount) (ready v1.Condition) {
	ready = crd.Ready
	ready.LastTransitionTime = v1.Now()
	ready.ObservedGeneration = serviceAccount.Status.ObservedGeneration
	if len(r.errors) == 0 {
		ready.Status = v1.ConditionTrue
		ready.Reason = crd.Validated
	} else {
		ready.Status = v1.ConditionFalse
		ready.Reason = crd.ValidationError
		ready.Message = strings.Join(r.errors, ";")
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
// Those protected (seeded by the hub) are never deleted: the CR being
// deleted did not create them. Without this, a CR named for one seeded
// by the hub would delete it (and cascade its tokens) when removed.
func (r *Reconciler) deleted(name string) (err error) {
	protected, err := r.protected(name)
	if err != nil {
		return
	}
	if protected {
		Log.Info(
			"WARNING: service account protected (hub seeded). not deleted.",
			"name",
			name)
		return
	}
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
	// Those created using the API are not declared by CR and are
	// never deleted. The (stored) id is not CR input so this cannot
	// be delegated to the CRD.
	if m.ID >= auth.LastId {
		Log.Info(
			"WARNING: service account created using the API. not deleted.",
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

// protected returns true when the service account is seeded by the hub.
func (r *Reconciler) protected(name string) (b bool, err error) {
	list, err := auth.Domain().ProtectedServiceAccounts()
	if err != nil {
		return
	}
	for i := range list {
		if list[i].Name == name {
			b = true
			break
		}
	}
	return
}

// resolve returns the (model) service account declared by the CR.
// The service account is created as needed. Returns nil when the id
// or name is already in use by another. The id range is enforced by
// the CRD and not re-validated here.
func (r *Reconciler) resolve(p *ServiceAccount) (m *model.ServiceAccount, err error) {
	spec := &p.Spec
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
// Roles not found are rejected (reported by the Ready condition) and skipped.
func (r *Reconciler) roles(p *ServiceAccount) (roles []model.Role, err error) {
	roles = []model.Role{}
	for _, name := range p.Spec.Roles {
		m := model.Role{}
		fErr := r.DB.First(&m, "Name = ?", name).Error
		if fErr != nil {
			if errors.Is(fErr, gorm.ErrRecordNotFound) {
				Log.Info("Role not-found: " + name)
				r.reject("role not found: " + name)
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
	r.reject(reason)
}

// reject records a (validation) reason the CR could not be reconciled.
func (r *Reconciler) reject(reason string) {
	for _, found := range r.errors {
		if found == reason {
			return
		}
	}
	r.errors = append(r.errors, reason)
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
		// The declared Secret is vetted before the working token is
		// revoked so that a rejected name does not leave the consumer
		// without a credential.
		_, usable, nErr := r.usable(p)
		if nErr != nil {
			err = nErr
			return
		}
		if !usable {
			return
		}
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
		if granted {
			return
		}
		adopted, nErr := r.readopt(p)
		if nErr != nil {
			err = nErr
			return
		}
		if adopted {
			return
		}
		err = r.revoke(p)
		if err != nil {
			return
		}
		err = r.grant(p)
	}
	return
}

// granted returns true when the Secret contains the recorded token.
// The Secret is matched to the token (by digest) rather than merely
// found by name. A Secret replaced with one that has no (or another)
// token would otherwise be reported as granted and never repaired.
func (r *Reconciler) granted(p *ServiceAccount) (b bool, err error) {
	secret, err := r.secret(p.Status.TokenSecret)
	if err != nil {
		if k8serr.IsNotFound(err) {
			err = nil
		}
		return
	}
	if !r.ownedBy(secret, p) {
		return
	}
	token := r.tokenOf(secret)
	if token == nil {
		return
	}
	b = token.ID == p.Status.TokenID
	return
}

// tokenOf returns the token contained by the Secret.
// Returns nil when the Secret has no token, the token is not found
// or the token is expired or about to expire. The cache returns expired
// tokens until they are reaped (an hour later), so without this an expired
// token would be reported as granted while consumers are denied.
func (r *Reconciler) tokenOf(secret *core.Secret) (m *auth.Token) {
	b, found := secret.Data[settings.EnvHubToken]
	if !found || len(b) == 0 {
		return
	}
	found2, err := auth.Idp().Cache().FindToken(string(b))
	if err != nil {
		return
	}
	if time.Until(found2.Expiration) < r.regrant() {
		return
	}
	m = found2
	return
}

// regrant returns how long before expiration a token is granted again.
// Larger than RequeueAfter so that the token is granted again by
// a regular pass before it expires. Limited to a percentage of the
// lifespan so a short lifespan is not granted again on every pass.
func (r *Reconciler) regrant() (d time.Duration) {
	d = Settings.APIKey.Lifespan * RegrantPercent / 100
	if d > RegrantMax {
		d = RegrantMax
	}
	return
}

// readopt records the token contained by the declared Secret when it
// differs from the recorded token. Returns true when adopted.
// The recorded status may be stale: the CR is read from a cache that lags
// the status update of the pass that created the Secret. Replacing a Secret
// already holding a valid token would mint a token that is never recorded,
// and so never revoked. The superseded token is revoked.
func (r *Reconciler) readopt(p *ServiceAccount) (adopted bool, err error) {
	sa, err := r.subject(p)
	if err != nil || sa == nil {
		return
	}
	superseded := p.Status.TokenID
	adopted, err = r.adopt(p, sa)
	if err != nil || !adopted {
		return
	}
	if superseded == 0 || superseded == p.Status.TokenID {
		return
	}
	rErr := auth.Idp().Revoke(superseded)
	if rErr != nil && !errors.Is(rErr, gorm.ErrRecordNotFound) {
		err = liberr.Wrap(rErr)
	}
	return
}

// grant mints a token and creates the Secret containing it.
// An existing (owned) Secret already containing a valid token for the
// service account is adopted rather than replaced. Without this, a
// status update that failed after the Secret was created would leave
// the minted token orphaned: unrecorded and never revoked.
func (r *Reconciler) grant(p *ServiceAccount) (err error) {
	sa, err := r.subject(p)
	if err != nil || sa == nil {
		return
	}
	adopted, err := r.adopt(p, sa)
	if err != nil || adopted {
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

// adopt records the token contained by the declared Secret.
// Returns true when adopted. The Secret is adopted when it is owned
// by the CR and contains a (valid) token granted on the service
// account. This recovers a grant completed by a previous reconcile
// that failed before the status could be updated.
func (r *Reconciler) adopt(p *ServiceAccount, sa *auth.ServiceAccount) (b bool, err error) {
	secret, err := r.secret(p.Spec.TokenSecret)
	if err != nil {
		if k8serr.IsNotFound(err) {
			err = nil
		}
		return
	}
	if !r.ownedBy(secret, p) {
		return
	}
	token := r.tokenOf(secret)
	if token == nil {
		return
	}
	if token.ServiceAccountID == nil || *token.ServiceAccountID != sa.ID {
		return
	}
	p.Status.TokenID = token.ID
	p.Status.TokenSecret = p.Spec.TokenSecret
	b = true
	Log.Info(
		"Service account token adopted.",
		"name",
		p.Name,
		"secret",
		p.Spec.TokenSecret,
		"id",
		token.ID)
	return
}

// revoke revokes the recorded token and deletes its Secret.
// Only the recorded token is revoked. Tokens created using the
// API are not managed by the CR and are left intact.
func (r *Reconciler) revoke(p *ServiceAccount) (err error) {
	if p.Status.TokenID > 0 {
		// The error is returned (not logged) so the revoke is retried.
		// Clearing the recorded id would leave the token valid for its
		// (long) lifespan with nothing left to revoke it. A token that
		// is already gone is not an error.
		rErr := auth.Idp().Revoke(p.Status.TokenID)
		if rErr != nil && !errors.Is(rErr, gorm.ErrRecordNotFound) {
			err = liberr.Wrap(rErr)
			return
		}
	}
	if p.Status.TokenSecret != "" {
		secret, fErr := r.secret(p.Status.TokenSecret)
		switch {
		case fErr == nil:
			if r.ownedBy(secret, p) {
				err = r.delete(secret)
				if err != nil {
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
// An existing Secret owned by the CR is deleted.
func (r *Reconciler) owned(p *ServiceAccount) (b bool, err error) {
	secret, b, err := r.usable(p)
	if err != nil || !b || secret == nil {
		return
	}
	err = r.delete(secret)
	if err != nil {
		b = false
	}
	return
}

// usable returns true when the declared Secret name may be used by the CR.
// The name is usable when no Secret exists or the existing Secret is owned
// by the CR. The existing (owned) Secret is returned. A Secret owned by
// another resource is reported. Nothing is modified.
func (r *Reconciler) usable(p *ServiceAccount) (secret *core.Secret, b bool, err error) {
	found, err := r.secret(p.Spec.TokenSecret)
	switch {
	case err == nil:
		if !r.ownedBy(found, p) {
			Log.Info(
				"WARNING: secret owned by another resource. not replaced.",
				"name",
				p.Spec.TokenSecret)
			r.reject("secret (" + p.Spec.TokenSecret + ") owned by another resource")
			return
		}
		secret = found
	case k8serr.IsNotFound(err):
		err = nil
	default:
		err = liberr.Wrap(err)
		return
	}
	b = true
	return
}

// delete deletes the Secret.
// The UID is sent as a precondition so that a Secret replaced after
// the ownership check (and before the delete) is not deleted. The
// resulting conflict is returned so the next reconcile re-evaluates.
func (r *Reconciler) delete(secret *core.Secret) (err error) {
	err = r.Direct.Delete(
		context.TODO(),
		secret,
		k8s.Preconditions{UID: &secret.UID})
	if err != nil {
		if k8serr.IsNotFound(err) {
			err = nil
			return
		}
		err = liberr.Wrap(err)
	}
	return
}

// ownedBy returns true when the Secret is owned by the CR.
// The apiVersion and UID are matched (in addition to the kind and
// name) because the kind alone is ambiguous: core/v1 also defines
// a ServiceAccount. The UID distinguishes CR instances.
func (r *Reconciler) ownedBy(secret *core.Secret, p *ServiceAccount) (b bool) {
	for _, ref := range secret.OwnerReferences {
		if ref.APIVersion == crd.SchemeGroupVersion.String() &&
			ref.Kind == Kind &&
			ref.Name == p.Name &&
			ref.UID == p.UID {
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
