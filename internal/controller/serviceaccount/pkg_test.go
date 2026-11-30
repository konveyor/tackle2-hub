package serviceaccount

import (
	"context"
	"testing"

	"github.com/konveyor/tackle2-hub/internal/auth"
	"github.com/konveyor/tackle2-hub/internal/database"
	hubk8s "github.com/konveyor/tackle2-hub/internal/k8s"
	crd "github.com/konveyor/tackle2-hub/internal/k8s/api/tackle/v1alpha1"
	"github.com/konveyor/tackle2-hub/internal/model"
	"github.com/konveyor/tackle2-hub/shared/settings"
	. "github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8s "sigs.k8s.io/controller-runtime/pkg/client"
)

// setup returns a reconciler with a seeded domain and test database.
func setup(t *testing.T) (r Reconciler, g *WithT) {
	g = NewGomegaWithT(t)
	disconnected := Settings.Disconnected
	namespace := Settings.Namespace
	domain := auth.Domain()
	idp := auth.Idp()
	t.Cleanup(func() {
		Settings.Disconnected = disconnected
		Settings.Namespace = namespace
		auth.SetDomain(domain)
		auth.SetIdp(idp)
	})
	Settings.Disconnected = true
	Settings.Namespace = "konveyor-tackle"
	db, err := database.OpenTest()
	g.Expect(err).To(BeNil())
	err = db.AutoMigrate(
		&model.IdpClient{},
		&model.User{},
		&model.ServiceAccount{},
		&model.Role{},
		&model.Token{},
		&model.Grant{},
		&model.RsaKey{},
		&model.IdpIdentity{},
		&model.Task{},
		&model.Bucket{})
	g.Expect(err).To(BeNil())
	client, err := hubk8s.NewClient()
	g.Expect(err).To(BeNil())
	tenant := auth.NewTenant(db, client)
	err = tenant.Load()
	g.Expect(err).To(BeNil())
	err = tenant.Seed()
	g.Expect(err).To(BeNil())
	auth.SetDomain(tenant)
	p, err := auth.New(db, tenant)
	g.Expect(err).To(BeNil())
	auth.SetIdp(p)
	r = Reconciler{
		Client: client,
		Direct: client,
		DB:     db,
		Log:    Log,
	}
	return
}

// cr returns a ServiceAccount CR.
func cr(id uint, name string) (p *ServiceAccount) {
	p = &ServiceAccount{
		ObjectMeta: meta.ObjectMeta{
			Name:      name,
			Namespace: Settings.Namespace,
			UID:       types.UID("uid-" + name),
		},
		Spec: crd.ServiceAccountSpec{
			ID:    id,
			Roles: []string{"addon"},
		},
	}
	return
}

// TestResolve tests resolving (and creating) the service account declared by a CR.
func TestResolve(t *testing.T) {
	r, g := setup(t)

	// Created.
	p := cr(100, "discovery.service")
	m, err := r.resolve(p)
	g.Expect(err).To(BeNil())
	g.Expect(m).NotTo(BeNil())
	g.Expect(m.ID).To(Equal(uint(100)))
	g.Expect(m.Name).To(Equal("discovery.service"))
	g.Expect(m.Subject).NotTo(BeEmpty())

	// Idempotent: resolves the same row.
	again, err := r.resolve(p)
	g.Expect(err).To(BeNil())
	g.Expect(again).NotTo(BeNil())
	g.Expect(again.ID).To(Equal(uint(100)))
	g.Expect(again.Subject).To(Equal(m.Subject))

	// Discarded: id already used by another service account.
	other := cr(100, "other.service")
	m, err = r.resolve(other)
	g.Expect(err).To(BeNil())
	g.Expect(m).To(BeNil())

	// Discarded: name already used by another service account.
	other = cr(200, "discovery.service")
	m, err = r.resolve(other)
	g.Expect(err).To(BeNil())
	g.Expect(m).To(BeNil())

	// Discarded: id below the range reserved for CR declared.
	other = cr(auth.FirstSaResourceId-1, "too.low")
	m, err = r.resolve(other)
	g.Expect(err).To(BeNil())
	g.Expect(m).To(BeNil())

	// Discarded: id at/above the range reserved for CR declared.
	other = cr(auth.LastId, "too.high")
	m, err = r.resolve(other)
	g.Expect(err).To(BeNil())
	g.Expect(m).To(BeNil())

	// Discarded: name owned by a hub seeded service account.
	other = cr(200, "task.addon")
	m, err = r.resolve(other)
	g.Expect(err).To(BeNil())
	g.Expect(m).To(BeNil())
}

// TestRoles tests resolving roles granted by a CR.
func TestRoles(t *testing.T) {
	r, g := setup(t)

	p := cr(100, "discovery.service")
	roles, err := r.roles(p)
	g.Expect(err).To(BeNil())
	g.Expect(roles).To(HaveLen(1))
	g.Expect(roles[0].Name).To(Equal("addon"))

	// Unknown roles are skipped.
	p.Spec.Roles = []string{"addon", "not-a-role"}
	roles, err = r.roles(p)
	g.Expect(err).To(BeNil())
	g.Expect(roles).To(HaveLen(1))

	p.Spec.Roles = nil
	roles, err = r.roles(p)
	g.Expect(err).To(BeNil())
	g.Expect(roles).To(BeEmpty())
}

// TestChanged tests reconciling the service account declared by a CR.
func TestChanged(t *testing.T) {
	r, g := setup(t)

	p := cr(100, "discovery.service")
	p.Spec.Description = "Discovery."
	err := r.changed(p)
	g.Expect(err).To(BeNil())

	m := &model.ServiceAccount{}
	err = r.DB.Preload("Roles").First(m, uint(100)).Error
	g.Expect(err).To(BeNil())
	g.Expect(m.Name).To(Equal("discovery.service"))
	g.Expect(m.Description).To(Equal("Discovery."))
	g.Expect(m.Roles).To(HaveLen(1))

	// Cached.
	cached, err := auth.Idp().Cache().FindSaByName("discovery.service")
	g.Expect(err).To(BeNil())
	g.Expect(cached.ID).To(Equal(uint(100)))

	// Updated: description and roles replaced.
	p.Spec.Description = "Updated."
	p.Spec.Roles = nil
	err = r.changed(p)
	g.Expect(err).To(BeNil())
	m = &model.ServiceAccount{}
	err = r.DB.Preload("Roles").First(m, uint(100)).Error
	g.Expect(err).To(BeNil())
	g.Expect(m.Description).To(Equal("Updated."))
	g.Expect(m.Roles).To(BeEmpty())
}

// TestDeleted tests pruning service accounts no longer declared by a CR.
func TestDeleted(t *testing.T) {
	r, g := setup(t)

	p := cr(100, "discovery.service")
	err := r.changed(p)
	g.Expect(err).To(BeNil())

	// Deleted.
	err = r.deleted("discovery.service")
	g.Expect(err).To(BeNil())
	m := &model.ServiceAccount{}
	err = r.DB.First(m, uint(100)).Error
	g.Expect(err).NotTo(BeNil())

	// Not cached.
	_, err = auth.Idp().Cache().FindSaByName("discovery.service")
	g.Expect(err).NotTo(BeNil())

	// Unknown name is not an error.
	err = r.deleted("not-a-service-account")
	g.Expect(err).To(BeNil())

	// Service accounts seeded by the hub are not deleted.
	// A CR named for one must not be able to remove it.
	err = r.deleted("task.addon")
	g.Expect(err).To(BeNil())
	err = r.DB.First(m, "Name = ?", "task.addon").Error
	g.Expect(err).To(BeNil())
}

// TestToken tests the token/Secret state machine.
func TestToken(t *testing.T) {
	r, g := setup(t)

	p := cr(100, "discovery.service")
	err := r.changed(p)
	g.Expect(err).To(BeNil())

	// Not declared: nothing granted.
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).To(Equal(uint(0)))
	g.Expect(p.Status.TokenSecret).To(BeEmpty())

	// Declared: granted.
	p.Spec.TokenSecret = "discovery-token"
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).NotTo(Equal(uint(0)))
	g.Expect(p.Status.TokenSecret).To(Equal("discovery-token"))
	secret, err := r.secret("discovery-token")
	g.Expect(err).To(BeNil())
	g.Expect(secret.Data).To(HaveKey(settings.EnvHubToken))
	g.Expect(secret.Data[settings.EnvHubToken]).NotTo(BeEmpty())
	g.Expect(secret.OwnerReferences).To(HaveLen(1))
	g.Expect(secret.OwnerReferences[0].Kind).To(Equal(Kind))

	// Unchanged: no-op.
	granted := p.Status.TokenID
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).To(Equal(granted))

	// Secret deleted: re-granted.
	// The token id may be reused by the database so the granted
	// token itself is compared.
	issued := secret.Data[settings.EnvHubToken]
	err = r.Direct.Delete(context.TODO(), secret)
	g.Expect(err).To(BeNil())
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).NotTo(Equal(uint(0)))
	secret, err = r.secret("discovery-token")
	g.Expect(err).To(BeNil())
	g.Expect(secret.Data[settings.EnvHubToken]).NotTo(Equal(issued))

	// Renamed: old Secret deleted, new Secret created.
	issued = secret.Data[settings.EnvHubToken]
	p.Spec.TokenSecret = "discovery-token-2"
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenSecret).To(Equal("discovery-token-2"))
	_, err = r.secret("discovery-token")
	g.Expect(err).NotTo(BeNil())
	secret, err = r.secret("discovery-token-2")
	g.Expect(err).To(BeNil())
	g.Expect(secret.Data[settings.EnvHubToken]).NotTo(Equal(issued))

	// Cleared: revoked and Secret deleted.
	granted = p.Status.TokenID
	p.Spec.TokenSecret = ""
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).To(Equal(uint(0)))
	g.Expect(p.Status.TokenSecret).To(BeEmpty())
	_, err = r.secret("discovery-token-2")
	g.Expect(err).NotTo(BeNil())
	m := &model.Token{}
	err = r.DB.First(m, granted).Error
	g.Expect(err).NotTo(BeNil())
}

// TestTokenPreservesApiTokens tests that revoke only revokes the recorded token.
func TestTokenPreservesApiTokens(t *testing.T) {
	r, g := setup(t)

	p := cr(100, "discovery.service")
	p.Spec.TokenSecret = "discovery-token"
	err := r.changed(p)
	g.Expect(err).To(BeNil())
	err = r.token(p)
	g.Expect(err).To(BeNil())

	// A token created using the API (not managed by the CR).
	sa, err := auth.Idp().Cache().FindSaByName("discovery.service")
	g.Expect(err).To(BeNil())
	other, err := auth.Idp().NewToken(sa.Subject, 0)
	g.Expect(err).To(BeNil())

	p.Spec.TokenSecret = ""
	err = r.token(p)
	g.Expect(err).To(BeNil())

	// The API created token survives.
	m := &model.Token{}
	err = r.DB.First(m, other.ID).Error
	g.Expect(err).To(BeNil())
}

// TestTokenIdMismatch tests that a token is not granted when the service
// account resolved by name is declared elsewhere.
func TestTokenIdMismatch(t *testing.T) {
	r, g := setup(t)

	// CR declares a name owned by a hub seeded service account.
	p := cr(100, "task.addon")
	p.Spec.TokenSecret = "stolen-token"
	err := r.changed(p)
	g.Expect(err).To(BeNil())

	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).To(Equal(uint(0)))
	g.Expect(p.Status.TokenSecret).To(BeEmpty())
	_, err = r.secret("stolen-token")
	g.Expect(err).NotTo(BeNil())
}

// TestTokenForeignSecret tests that a Secret owned by another resource
// is not replaced.
func TestTokenForeignSecret(t *testing.T) {
	r, g := setup(t)

	p := cr(100, "discovery.service")
	err := r.changed(p)
	g.Expect(err).To(BeNil())

	foreign := &core.Secret{
		ObjectMeta: meta.ObjectMeta{
			Namespace: Settings.Namespace,
			Name:      "discovery-token",
			OwnerReferences: []meta.OwnerReference{
				{
					APIVersion: crd.SchemeGroupVersion.String(),
					Kind:       Kind,
					Name:       "other",
					UID:        "uid-other",
				},
			},
		},
		Data: map[string][]byte{
			settings.EnvHubToken: []byte("not-mine"),
		},
	}
	err = r.Direct.Create(context.TODO(), foreign)
	g.Expect(err).To(BeNil())

	p.Spec.TokenSecret = "discovery-token"
	err = r.token(p)
	g.Expect(err).To(BeNil())
	g.Expect(p.Status.TokenID).To(Equal(uint(0)))

	// Not replaced.
	found := &core.Secret{}
	err = r.Direct.Get(
		context.TODO(),
		k8s.ObjectKey{Namespace: Settings.Namespace, Name: "discovery-token"},
		found)
	g.Expect(err).To(BeNil())
	g.Expect(found.Data[settings.EnvHubToken]).To(Equal([]byte("not-mine")))
}

// TestStatusChanged tests detecting a (material) status change.
func TestStatusChanged(t *testing.T) {
	g := NewGomegaWithT(t)
	r := Reconciler{}

	reported := crd.ServiceAccountStatus{
		ObservedGeneration: 1,
		TokenID:            2,
		TokenSecret:        "token",
		Conditions: []meta.Condition{
			{Type: "Ready", Status: meta.ConditionTrue, Reason: "Validated"},
		},
	}
	wanted := reported
	wanted.Conditions = []meta.Condition{
		{Type: "Ready", Status: meta.ConditionTrue, Reason: "Validated"},
	}
	g.Expect(r.statusChanged(&reported, &wanted)).To(BeFalse())

	// LastTransitionTime alone is not a change.
	wanted.Conditions[0].LastTransitionTime = meta.Now()
	g.Expect(r.statusChanged(&reported, &wanted)).To(BeFalse())

	// Generation.
	changed := wanted
	changed.ObservedGeneration = 2
	g.Expect(r.statusChanged(&reported, &changed)).To(BeTrue())

	// Token.
	changed = wanted
	changed.TokenID = 3
	g.Expect(r.statusChanged(&reported, &changed)).To(BeTrue())

	changed = wanted
	changed.TokenSecret = "other"
	g.Expect(r.statusChanged(&reported, &changed)).To(BeTrue())

	// Condition status.
	changed = wanted
	changed.Conditions = []meta.Condition{
		{Type: "Ready", Status: meta.ConditionFalse, Reason: "ValidationError"},
	}
	g.Expect(r.statusChanged(&reported, &changed)).To(BeTrue())

	// Condition count.
	changed = wanted
	changed.Conditions = nil
	g.Expect(r.statusChanged(&reported, &changed)).To(BeTrue())
}

// TestOwnedBy tests Secret ownership.
func TestOwnedBy(t *testing.T) {
	g := NewGomegaWithT(t)
	r := Reconciler{}
	p := cr(100, "discovery.service")

	secret := &core.Secret{}
	g.Expect(r.ownedBy(secret, p)).To(BeFalse())

	secret.OwnerReferences = []meta.OwnerReference{
		{Kind: Kind, Name: "other"},
	}
	g.Expect(r.ownedBy(secret, p)).To(BeFalse())

	secret.OwnerReferences = []meta.OwnerReference{
		{Kind: "Task", Name: "discovery.service"},
	}
	g.Expect(r.ownedBy(secret, p)).To(BeFalse())

	secret.OwnerReferences = []meta.OwnerReference{
		{Kind: Kind, Name: "discovery.service"},
	}
	g.Expect(r.ownedBy(secret, p)).To(BeTrue())
}
