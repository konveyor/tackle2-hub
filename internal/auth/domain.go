package auth

import (
	"context"
	"crypto/tls"
	"embed"
	"io/fs"
	"net/url"
	"sort"
	"strings"

	"github.com/google/uuid"
	liberr "github.com/jortel/go-utils/error"
	"github.com/konveyor/tackle2-hub/internal/auth/seed"
	"github.com/konveyor/tackle2-hub/internal/database"
	crd "github.com/konveyor/tackle2-hub/internal/k8s/api/tackle/v1alpha1"
	"github.com/konveyor/tackle2-hub/internal/model"
	"github.com/konveyor/tackle2-hub/internal/secret"
	"gopkg.in/yaml.v2"
	"gorm.io/gorm"
	core "k8s.io/api/core/v1"
	k8sClient "sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	//go:embed seed
	seedFS  embed.FS
	seedDir fs.FS
)

const (
	// LastId is the upper bound (exclusive) of the id range for seeded
	// resources.
	LastId = 1000
)

func init() {
	SetDomain(NewTenant(nil, nil))
	var err error
	seedDir, err = fs.Sub(seedFS, "seed")
	if err != nil {
		panic(err)
	}
}

// NewTenant returns a new RBAC domain manager.
func NewTenant(db *gorm.DB, client k8sClient.Client) *Tenant {
	return &Tenant{
		DB:          db,
		client:      client,
		roleByName:  make(map[string]uint),
		scopeByName: make(map[string]Scope),
		resources: map[string]bool{
			ADMIN: true,
		},
	}
}

// Tenant the RBAC domain.
type Tenant struct {
	DB              *gorm.DB
	client          k8sClient.Client
	resources       map[string]bool
	roleByName      map[string]uint
	scopeByName     map[string]Scope
	clients         []IdpClient
	roles           []seed.Role
	users           []seed.User
	serviceAccounts []seed.ServiceAccount
	Idp             IdentityProvider
	Ldap            LdapProvider
}

// Register registers a scope resource.
func (d *Tenant) Register(resource string) {
	if resource != "" {
		d.resources[resource] = true
	}
}

// Resources returns a list of registered resources.
func (d *Tenant) Resources() (resources []string) {
	for resource := range d.resources {
		resources = append(resources, resource)
	}
	sort.Strings(resources)
	return
}

// Scopes returns the list of known scopes.
func (d *Tenant) Scopes() (scopes []string) {
	for s := range d.scopeByName {
		scopes = append(scopes, s)
	}
	sort.Strings(scopes)
	return
}

// HasScope returns true when the domain has the scope.
func (d *Tenant) HasScope(scope string) (found bool) {
	_, found = d.scopeByName[scope]
	return
}

// ProtectedServiceAccounts returns the service accounts seeded by the hub.
// These are defined by (embedded) serviceaccounts.yaml and are referenced
// by name within the hub. They are protected: they may not be declared or
// deleted by CR.
func (d *Tenant) ProtectedServiceAccounts() (list []seed.ServiceAccount, err error) {
	b, err := fs.ReadFile(seedDir, "serviceaccounts.yaml")
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	err = yaml.Unmarshal(b, &list)
	if err != nil {
		err = liberr.Wrap(err)
	}
	return
}

// Load the domain.
func (d *Tenant) Load() (err error) {
	err = d.getIdp()
	if err != nil {
		return
	}
	err = d.getLdap()
	if err != nil {
		return
	}
	d.clients, err = d.getClientResources()
	if err != nil {
		return
	}
	d.roles, err = d.readRoles()
	if err != nil {
		return
	}
	d.users, err = d.readUsers()
	if err != nil {
		return
	}
	seeded, err := d.readServiceAccounts()
	if err != nil {
		return
	}
	defined, err := d.getSaResources()
	if err != nil {
		return
	}
	stored, err := d.fetchServiceAccounts(d.DB)
	if err != nil {
		return
	}
	d.serviceAccounts = d.mergeSaResources(seeded, defined, stored)
	return
}

// Seed seeds roles, clients, and users.
func (d *Tenant) Seed() (err error) {
	database.PK.Begin(d.DB, Role{}, LastId)
	database.PK.Begin(d.DB, IdpClient{}, LastId)
	database.PK.Begin(d.DB, User{}, LastId)
	database.PK.Begin(d.DB, ServiceAccount{}, LastId)
	var resources []string
	for r := range d.resources {
		resources = append(resources, r)
	}
	sort.Strings(resources)
	err = d.DB.Transaction(
		func(tx *gorm.DB) (err error) {
			d.buildScopes()
			err = d.seedRoles(tx)
			if err != nil {
				return
			}
			err = d.pruneScopes(tx)
			if err != nil {
				return
			}
			err = d.buildRoleMap(tx)
			if err != nil {
				return
			}
			err = d.seedClients(tx)
			if err != nil {
				return
			}
			err = d.seedUsers(tx)
			if err != nil {
				return
			}
			err = d.seedServiceAccounts(tx)
			return
		})
	if err != nil {
		err = liberr.Wrap(err)
	}
	return
}

// String returns a string representation.
func (d Tenant) String() (s string) {
	clone := d
	clone.DB = nil
	clone.client = nil
	clone.Idp.TLS = nil
	clone.Ldap.TLS = nil
	clone.Idp.ClientSecret = "****"
	clone.Ldap.Password = "****"
	b, _ := yaml.Marshal(clone)
	s = string(b)
	return
}

// buildScopes builds the map of scopes.
func (d *Tenant) buildScopes() {
	for resource := range d.resources {
		for _, verb := range verbs {
			scope := Scope{
				Resource: resource,
				Method:   verb,
			}
			d.scopeByName[scope.String()] = scope
		}
	}
	return
}

// buildRoleMap reads all roles and builds name->ID map.
func (d *Tenant) buildRoleMap(db *gorm.DB) (err error) {
	var list []Role
	err = db.Find(&list).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	d.roleByName = make(map[string]uint)
	for _, role := range list {
		d.roleByName[role.Name] = role.ID
	}
	return
}

// buildRoleScopes builds scope strings from a role definition.
func (d *Tenant) buildRoleScopes(role seed.Role) (scopes []string) {
	scopeSet := make(map[string]bool)
	for _, r := range role.Resources {
		for _, m := range r.Verbs {
			scope := Scope{Resource: r.Name, Method: m}
			for _, s := range scope.ExpandWith(d.Resources()) {
				scopeStr := s.String()
				if !d.HasScope(scopeStr) {
					Log.Info(
						"Role has unknown scope.",
						"name",
						role.Name,
						"scope",
						scopeStr)
					continue
				}
				scopeSet[scopeStr] = true
			}
		}
	}
	for scopeStr := range scopeSet {
		scopes = append(scopes, scopeStr)
	}
	sort.Strings(scopes)
	return
}

// buildUserRoles builds role list from a user definition.
func (d *Tenant) buildUserRoles(user seed.User) (roles []Role) {
	roleMap := make(map[uint]bool)
	for _, roleName := range user.Roles {
		roleID, found := d.roleByName[roleName]
		if !found {
			Log.Info("Role not-found: " + roleName)
			continue
		}
		roleMap[roleID] = true
	}
	for roleID := range roleMap {
		roles = append(roles, Role{
			Model: Model{ID: roleID},
		})
	}
	return
}

// buildSaRoles builds role list from a service account definition.
func (d *Tenant) buildSaRoles(sa seed.ServiceAccount) (roles []Role) {
	roleMap := make(map[uint]bool)
	for _, roleName := range sa.Roles {
		roleID, found := d.roleByName[roleName]
		if !found {
			Log.Info("Role not-found: " + roleName)
			continue
		}
		roleMap[roleID] = true
	}
	for roleID := range roleMap {
		roles = append(roles, Role{
			Model: Model{ID: roleID},
		})
	}
	return
}

// clientPatch computes the client reconciliation patch from CRD clients.
func (d *Tenant) clientPatch(existing map[string]IdpClient, wanted []IdpClient) (patch *IdpClientPatch) {
	patch = &IdpClientPatch{
		db: d.DB,
	}
	wantedMap := make(map[string]IdpClient)
	for _, client := range wanted {
		wantedMap[client.ClientId] = client
	}
	for clientId, client := range existing {
		if client.ID < LastId {
			if _, found := wantedMap[clientId]; !found {
				patch.toDelete = append(patch.toDelete, client.ID)
			}
		}
	}
	for _, resource := range wanted {
		if existingClient, found := existing[resource.ClientId]; found {
			updated := resource
			updated.Model = existingClient.Model
			updated.Subject = existingClient.Subject
			patch.toUpdate = append(patch.toUpdate, updated)
		} else {
			newClient := resource
			newClient.Subject = uuid.New().String()
			patch.toCreate = append(patch.toCreate, newClient)
		}
	}
	return
}

// fetchClients fetches existing clients from database.
func (d *Tenant) fetchClients(db *gorm.DB) (clients map[string]IdpClient, err error) {
	var list []IdpClient
	err = db.Find(&list).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	clients = make(map[string]IdpClient)
	for _, c := range list {
		clients[c.ClientId] = c
	}
	return
}

// fetchRoles fetches existing roles from database.
func (d *Tenant) fetchRoles(db *gorm.DB) (roles map[string]Role, err error) {
	var list []Role
	err = db.Find(&list).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	roles = make(map[string]Role)
	for _, r := range list {
		roles[r.Name] = r
	}
	return
}

// fetchUsers fetches existing users from database.
func (d *Tenant) fetchUsers(db *gorm.DB) (users map[string]User, err error) {
	var list []User
	err = db.Find(&list).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	users = make(map[string]User)
	for _, u := range list {
		users[u.Login] = u
	}
	return
}

// fetchServiceAccounts fetches existing service accounts from database.
func (d *Tenant) fetchServiceAccounts(db *gorm.DB) (accounts map[string]ServiceAccount, err error) {
	var list []ServiceAccount
	err = db.Find(&list).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	accounts = make(map[string]ServiceAccount)
	for _, sa := range list {
		accounts[sa.Name] = sa
	}
	return
}

// pruneScopes removes unknown scopes from user-created roles.
// Runs during seeding after scope generation to ensure custom roles
// don't reference obsolete or unregistered scopes.
func (d *Tenant) pruneScopes(tx *gorm.DB) (err error) {
	roles := []Role{}
	err = tx.Find(&roles, "id > ?", LastId).Error
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, role := range roles {
		kept := []string{}
		pruned := false
		for _, scope := range role.Scopes {
			if !d.HasScope(scope) {
				pruned = true
				Log.Info("Unknown scope pruned",
					"role",
					role.Name,
					"scope",
					scope)
			} else {
				kept = append(kept, scope)
			}
		}
		if pruned {
			role.Scopes = kept
			err = tx.Save(&role).Error
			if err != nil {
				err = liberr.Wrap(err)
				return
			}
		}
	}
	return
}

// readRoles reads role definitions from roles.yaml.
func (d *Tenant) readRoles() (roles []seed.Role, err error) {
	b, err := fs.ReadFile(seedDir, "roles.yaml")
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	err = yaml.Unmarshal(b, &roles)
	if err != nil {
		err = liberr.Wrap(err)
	}
	return
}

// readUsers reads user definitions from users.yaml.
func (d *Tenant) readUsers() (users []seed.User, err error) {
	b, err := fs.ReadFile(seedDir, "users.yaml")
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	err = yaml.Unmarshal(b, &users)
	if err != nil {
		err = liberr.Wrap(err)
	}
	return
}

// readServiceAccounts reads service account definitions from serviceaccounts.yaml.
func (d *Tenant) readServiceAccounts() (list []seed.ServiceAccount, err error) {
	list, err = d.ProtectedServiceAccounts()
	return
}

// rolePatch computes the role reconciliation patch.
func (d *Tenant) rolePatch(existing map[string]Role, wanted []seed.Role) (patch *RolePatch) {
	patch = &RolePatch{
		db: d.DB,
	}
	wantedMap := make(map[string]seed.Role)
	for _, role := range wanted {
		wantedMap[role.Name] = role
	}
	for name, role := range existing {
		if role.ID < LastId {
			if _, found := wantedMap[name]; !found {
				patch.toDelete = append(patch.toDelete, role.ID)
			}
		}
	}
	for _, role := range wanted {
		scopes := d.buildRoleScopes(role)
		if existingRole, found := existing[role.Name]; found {
			existingRole.Scopes = scopes
			patch.toUpdate = append(patch.toUpdate, existingRole)
		} else {
			newRole := Role{
				Name:   role.Name,
				Scopes: scopes,
			}
			newRole.ID = role.ID
			patch.toCreate = append(patch.toCreate, newRole)
		}
	}
	return
}

// seedClients seeds OIDC clients from CRDs.
// Preserves existing client IDs, deletes orphaned seeded clients (ID < LastId),
// and creates new clients with IDs from CRD spec.
func (d *Tenant) seedClients(db *gorm.DB) (err error) {
	existing, err := d.fetchClients(db)
	if err != nil {
		return
	}
	patch := d.clientPatch(existing, d.clients)
	err = patch.Apply(db)
	return
}

// seedRoles seeds roles from roles.yaml.
// Must be called after buildScopes to ensure scopes map is populated.
// Preserves existing role IDs, deletes orphaned seeded roles (ID < MaxId),
// and creates new roles with static IDs from YAML.
func (d *Tenant) seedRoles(db *gorm.DB) (err error) {
	existing, err := d.fetchRoles(db)
	if err != nil {
		return
	}
	patch := d.rolePatch(existing, d.roles)
	err = patch.Apply(db)
	return
}

// seedUsers seeds users and their role associations from users.yaml.
// Must be called after seedRoles to ensure role map is populated.
// Preserves existing user IDs, deletes orphaned seeded users (ID < MaxId),
// and creates new users with static IDs from YAML.
func (d *Tenant) seedUsers(db *gorm.DB) (err error) {
	existing, err := d.fetchUsers(db)
	if err != nil {
		return
	}
	patch := d.userPatch(existing, d.users)
	err = patch.Apply(db)
	return
}

// seedServiceAccounts seeds service accounts and their role associations.
// Must be called after buildRoleMap to ensure role map is populated.
func (d *Tenant) seedServiceAccounts(db *gorm.DB) (err error) {
	existing, err := d.fetchServiceAccounts(db)
	if err != nil {
		return
	}
	patch := d.saPatch(existing, d.serviceAccounts)
	err = patch.Apply(db)
	return
}

// userPatch computes the user reconciliation patch.
func (d *Tenant) userPatch(existing map[string]User, wanted []seed.User) (patch *UserPatch) {
	patch = &UserPatch{
		db: d.DB,
	}
	wantedMap := make(map[string]seed.User)
	for _, user := range wanted {
		wantedMap[user.Login] = user
	}
	for login, user := range existing {
		if user.ID < LastId {
			if _, found := wantedMap[login]; !found {
				patch.toDelete = append(patch.toDelete, user.ID)
			}
		}
	}
	for _, user := range wanted {
		roles := d.buildUserRoles(user)
		if existingUser, found := existing[user.Login]; found {
			patch.toUpdate = append(patch.toUpdate, userWithRoles{
				user:  existingUser,
				roles: roles,
			})
		} else {
			newUser := User{}
			newUser.ID = user.ID
			newUser.Login = user.Login
			newUser.Subject = uuid.New().String()
			newUser.Password = user.Password
			_, _ = secret.Encode(&newUser)
			patch.toCreate = append(patch.toCreate, userWithRoles{
				user:  newUser,
				roles: roles,
			})
		}
	}
	return
}

// saPatch computes the service account reconciliation patch.
func (d *Tenant) saPatch(existing map[string]ServiceAccount, wanted []seed.ServiceAccount) (patch *SAPatch) {
	patch = &SAPatch{
		db: d.DB,
	}
	wantedMap := make(map[string]seed.ServiceAccount)
	for _, sa := range wanted {
		wantedMap[sa.Name] = sa
	}
	for name, sa := range existing {
		if sa.ID < LastId {
			if _, found := wantedMap[name]; !found {
				patch.toDelete = append(patch.toDelete, sa.ID)
			}
		}
	}
	for _, sa := range wanted {
		roles := d.buildSaRoles(sa)
		if existingSA, found := existing[sa.Name]; found {
			existingSA.Description = sa.Description
			patch.toUpdate = append(patch.toUpdate, saWithRoles{
				sa:    existingSA,
				roles: roles,
			})
		} else {
			newSA := ServiceAccount{}
			newSA.ID = sa.ID
			newSA.Description = sa.Description
			newSA.Name = sa.Name
			newSA.Subject = uuid.New().String()
			patch.toCreate = append(patch.toCreate, saWithRoles{
				sa:    newSA,
				roles: roles,
			})
		}
	}
	return
}

// getClientResources returns client resources.
func (d *Tenant) getClientResources() (found []IdpClient, err error) {
	list := crd.IdpClientList{}
	opt := k8sClient.InNamespace(Settings.Namespace)
	err = d.client.List(context.Background(), &list, opt)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, m := range list.Items {
		client := IdpClient{
			ClientId:        m.Spec.ClientId,
			ApplicationType: m.Spec.ApplicationType,
			Grants:          m.Spec.Grants,
			RedirectURIs:    m.Spec.RedirectURIs,
			Scopes:          m.Spec.Scopes,
		}
		client.ID = m.Spec.ID
		ref := m.Spec.ClientSecret
		if ref != nil {
			client.Secret, err = d.getSecret(ref, "clientSecret")
			if err != nil {
				return
			}
		}

		found = append(found, client)
	}
	return
}

// getSaResources returns service account resources.
func (d *Tenant) getSaResources() (found []seed.ServiceAccount, err error) {
	list := crd.ServiceAccountList{}
	opt := k8sClient.InNamespace(Settings.Namespace)
	err = d.client.List(context.Background(), &list, opt)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, m := range list.Items {
		found = append(
			found,
			seed.ServiceAccount{
				ID:          m.Spec.ID,
				Description: m.Spec.Description,
				Name:        m.Name,
				Roles:       m.Spec.Roles,
			})
	}
	return
}

// mergeSaResources returns the seeded service accounts merged with those
// defined by CR. A CR defined service account is discarded (and reported)
// when it has no name, when its id is outside of the reserved range or
// when its id or name is already in use, or when either is owned by
// a stored service account other than the one declared. Discarding rather than failing
// ensures that one malformed CR cannot prevent the domain from loading.
func (d *Tenant) mergeSaResources(
	seeded, defined []seed.ServiceAccount,
	stored map[string]ServiceAccount) (merged []seed.ServiceAccount) {
	//
	merged = make([]seed.ServiceAccount, 0, len(seeded)+len(defined))
	merged = append(merged, seeded...)
	idUsed := make(map[uint]bool)
	nameUsed := make(map[string]bool)
	for _, sa := range seeded {
		idUsed[sa.ID] = true
		nameUsed[sa.Name] = true
	}
	storedIds := make(map[uint]string)
	for name, m := range stored {
		storedIds[m.ID] = name
	}
	for _, sa := range defined {
		reason := ""
		switch {
		case sa.Name == "":
			reason = "name not specified"
		case sa.ID >= LastId:
			reason = "id not within the reserved range"
		case idUsed[sa.ID]:
			reason = "id already in use"
		case nameUsed[sa.Name]:
			reason = "name already in use"
		case d.saOwned(stored, sa):
			reason = "name owned by another service account"
		case d.idOwned(storedIds, sa):
			reason = "id owned by another service account"
		}
		if reason != "" {
			Log.Info(
				"WARNING: service account (CR) discarded.",
				"name",
				sa.Name,
				"id",
				sa.ID,
				"reason",
				reason)
			continue
		}
		idUsed[sa.ID] = true
		nameUsed[sa.Name] = true
		merged = append(merged, sa)
	}
	return
}

// saOwned returns true when the name is owned by a stored service
// account other than the one declared. Without this, a CR naming a
// service account created using the API is merged and (because the
// patch matches by name) replaces its description and roles while
// keeping its id. The controller rejects the same declaration, so
// the two would otherwise disagree.
func (d *Tenant) saOwned(stored map[string]ServiceAccount, sa seed.ServiceAccount) (b bool) {
	m, found := stored[sa.Name]
	b = found && m.ID != sa.ID
	return
}

// idOwned returns true when the id is held by a stored service account
// with a different name. Without this, a CR listed before the one that
// holds the id is merged and the patch deletes the stored service account
// (and its tokens) to make room for it. The controller rejects the same
// declaration, so restarting must keep the owner the controller chose.
func (d *Tenant) idOwned(storedIds map[uint]string, sa seed.ServiceAccount) (b bool) {
	name, found := storedIds[sa.ID]
	b = found && name != sa.Name
	return
}

// getIdp get a federated identity provider.
func (d *Tenant) getIdp() (err error) {
	list := crd.IdentityProviderList{}
	opt := k8sClient.InNamespace(Settings.Namespace)
	err = d.client.List(context.Background(), &list, opt)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if len(list.Items) == 0 {
		d.Idp = IdentityProvider{}
		return
	}
	if len(list.Items) > 1 {
		sort.Slice(
			list.Items,
			func(i, j int) bool {
				ti := list.Items[i].CreationTimestamp
				tj := list.Items[j].CreationTimestamp
				return ti.Time.After(tj.Time)
			})
		Log.Info(
			"WARNING: multiple IdentityProvider found."+
				" The newest one will be used.",
			"count",
			len(list.Items),
			"selected",
			list.Items[0].Name)
	}
	m := &list.Items[0]
	m2 := IdentityProvider{}
	err = m2.with(m)
	if err != nil {
		return
	}
	ref := m.Spec.ClientSecret
	if ref != nil {
		m2.ClientSecret, err = d.getSecret(ref, "clientSecret")
		if err != nil {
			return
		}
	}
	d.Idp = m2
	return
}

// getLdap get a federated LDAP provider.
func (d *Tenant) getLdap() (err error) {
	list := crd.LdapProviderList{}
	opt := k8sClient.InNamespace(Settings.Namespace)
	err = d.client.List(context.Background(), &list, opt)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if len(list.Items) == 0 {
		d.Ldap = LdapProvider{}
		return
	}
	if len(list.Items) > 1 {
		sort.Slice(
			list.Items,
			func(i, j int) bool {
				ti := list.Items[i].CreationTimestamp
				tj := list.Items[j].CreationTimestamp
				return ti.Time.After(tj.Time)
			})
		Log.Info(
			"WARNING: multiple LdapProvider found."+
				" The newest one will be used.",
			"count",
			len(list.Items),
			"selected",
			list.Items[0].Name)
	}
	m := &list.Items[0]
	m2 := LdapProvider{}
	err = m2.with(m)
	if err != nil {
		return
	}
	ref := m.Spec.Password
	if ref != nil {
		m2.Password, err = d.getSecret(ref, "password")
		if err != nil {
			return
		}
	}
	d.Ldap = m2
	return
}

// secret returns the secret by key.
func (d *Tenant) getSecret(ref *core.ObjectReference, key string) (s string, err error) {
	secret := &core.Secret{}
	err = d.client.Get(
		context.Background(),
		k8sClient.ObjectKey{
			Namespace: ref.Namespace,
			Name:      ref.Name,
		},
		secret)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	b := secret.Data[key]
	s = string(b)
	return
}

//
// Patches
//

// UserPatch represents changes to reconcile users.
type UserPatch struct {
	db       *gorm.DB
	toDelete []uint
	toUpdate []userWithRoles
	toCreate []userWithRoles
}

// userWithRoles pairs database user with roles data.
type userWithRoles struct {
	user  User
	roles []Role
}

// Apply applies the user patch to the database.
func (p *UserPatch) Apply(db *gorm.DB) (err error) {
	if len(p.toDelete) > 0 {
		err = db.Delete(&User{}, "id IN ?", p.toDelete).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toUpdate {
		item := &p.toUpdate[i]
		roles := make([]model.Role, len(item.roles))
		for j := range item.roles {
			roles[j] = model.Role(item.roles[j])
		}
		err = db.Model(&item.user).Association("Roles").Replace(roles)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toCreate {
		item := &p.toCreate[i]
		err = db.Create(&item.user).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
		roles := make([]model.Role, len(item.roles))
		for j := range item.roles {
			roles[j] = model.Role(item.roles[j])
		}
		err = db.Model(&item.user).Association("Roles").Replace(roles)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	return
}

// SAPatch represents changes to reconcile service accounts.
type SAPatch struct {
	db       *gorm.DB
	toDelete []uint
	toUpdate []saWithRoles
	toCreate []saWithRoles
}

// saWithRoles pairs database service account with roles data.
type saWithRoles struct {
	sa    ServiceAccount
	roles []Role
}

// Apply applies the service account patch to the database.
func (p *SAPatch) Apply(db *gorm.DB) (err error) {
	if len(p.toDelete) > 0 {
		err = db.Delete(&ServiceAccount{}, "id IN ?", p.toDelete).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toUpdate {
		item := &p.toUpdate[i]
		err = db.Model(&item.sa).Select("Description").Updates(&item.sa).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
		roles := make([]model.Role, len(item.roles))
		for j := range item.roles {
			roles[j] = model.Role(item.roles[j])
		}
		err = db.Model(&item.sa).Association("Roles").Replace(roles)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toCreate {
		item := &p.toCreate[i]
		err = db.Create(&item.sa).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
		roles := make([]model.Role, len(item.roles))
		for j := range item.roles {
			roles[j] = model.Role(item.roles[j])
		}
		err = db.Model(&item.sa).Association("Roles").Replace(roles)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	return
}

// RolePatch represents changes to reconcile roles.
type RolePatch struct {
	db       *gorm.DB
	toDelete []uint
	toUpdate []Role
	toCreate []Role
}

// Apply applies the role patch to the database.
func (p *RolePatch) Apply(db *gorm.DB) (err error) {
	if len(p.toDelete) > 0 {
		err = db.Delete(&Role{}, "id IN ?", p.toDelete).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toUpdate {
		role := &p.toUpdate[i]
		err = db.Save(role).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toCreate {
		role := &p.toCreate[i]
		err = db.Create(role).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	return
}

// IdpClientPatch represents changes to reconcile clients from CRDs.
type IdpClientPatch struct {
	db       *gorm.DB
	toDelete []uint
	toUpdate []IdpClient
	toCreate []IdpClient
}

// Apply applies the client patch to the database.
func (p *IdpClientPatch) Apply(db *gorm.DB) (err error) {
	if len(p.toDelete) > 0 {
		err = db.Delete(&IdpClient{}, "id IN ?", p.toDelete).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toUpdate {
		m := &p.toUpdate[i]
		err = db.Save(m).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	for i := range p.toCreate {
		m := &p.toCreate[i]
		err = db.Create(m).Error
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	return
}

//
// Federated
//

// IdentityProvider defines a federated IdP.
type IdentityProvider struct {
	Enabled      bool
	Primary      bool
	Name         string
	Issuer       string
	ClientId     string
	ClientSecret string
	RedirectURI  string
	Scopes       []string
	TLS          *tls.Config
}

// Inject template values:
// - ${issuer}
// - ${issuer.proto}
// - ${issuer.host}
// - ${issuer.port}
// - ${issuer.path}
func (r *IdentityProvider) Inject(issuer string) {
	issuerURL, _ := url.Parse(issuer)
	for _, u := range []*string{
		&r.Issuer,
		&r.RedirectURI,
	} {
		*u = strings.Replace(*u, "${issuer}", issuer, -1)
		*u = strings.Replace(*u, "${issuer.proto}", issuerURL.Scheme, -1)
		*u = strings.Replace(*u, "${issuer.host}", issuerURL.Hostname(), -1)
		*u = strings.Replace(*u, "${issuer.port}", issuerURL.Port(), -1)
		*u = strings.Replace(*u, "${issuer.path}", issuerURL.Path, -1)
	}
}

// with populates self with the crd.
func (r *IdentityProvider) with(idp *crd.IdentityProvider) (err error) {
	r.Enabled = true
	r.Primary = idp.Spec.Primary
	r.Name = idp.Name
	r.Issuer = idp.Spec.Issuer
	r.ClientId = idp.Spec.ClientId
	r.RedirectURI = idp.Spec.RedirectURI
	r.Scopes = idp.Spec.Scopes
	r.TLS, err = idp.Spec.TLS.AsConfig()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	return
}

// LdapProvider defines a federated LDAP directory.
type LdapProvider struct {
	Enabled      bool
	Name         string
	Kind         string
	URL          string
	BaseDN       string
	BindDN       string
	Password     string
	UserFilter   string
	GroupFilter  string
	HasMemberOf  bool
	RoleMappings []MappingRule
	TLS          *tls.Config
}

// with populates self using the crd.
func (r *LdapProvider) with(ds *crd.LdapProvider) (err error) {
	r.Enabled = true
	r.Name = ds.Name
	r.Kind = ds.Spec.Kind
	r.URL = ds.Spec.URL
	r.BaseDN = ds.Spec.BaseDN
	r.BindDN = ds.Spec.BindDN
	r.UserFilter = ds.Spec.UserFilter
	r.GroupFilter = ds.Spec.GroupFilter
	r.HasMemberOf = ds.Spec.HasMemberOf
	for _, m := range ds.Spec.RoleMappings {
		r.RoleMappings = append(r.RoleMappings, MappingRule{
			Any:   m.Any,
			And:   m.And,
			Roles: m.Roles,
		})
	}
	r.TLS, err = ds.Spec.TLS.AsConfig()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	return
}
