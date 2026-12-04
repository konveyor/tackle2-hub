package model

import (
	"os"
	"path"
	"time"

	"github.com/google/uuid"
	liberr "github.com/jortel/go-utils/error"
	"github.com/konveyor/tackle2-hub/internal/migration/json"
	"gorm.io/gorm"
)

// Model Base model.
type Model struct {
	ID         uint      `gorm:"<-:create;primaryKey"`
	CreateTime time.Time `gorm:"<-:create;autoCreateTime"`
	CreateUser string    `gorm:"<-:create"`
	UpdateTime time.Time `gorm:"autoUpdateTime"`
	UpdateUser string
}

// PK sequence.
type PK struct {
	Kind   string `gorm:"<-:create;primaryKey"`
	LastID uint
}

// Setting hub settings.
type Setting struct {
	Model
	Key   string `gorm:"<-:create;uniqueIndex"`
	Value any    `gorm:"type:json;serializer:json"`
}

// As unmarshalls the value of the Setting into the `ptr` parameter.
func (r *Setting) As(ptr any) (err error) {
	bytes, err := json.Marshal(r.Value)
	if err != nil {
		err = liberr.Wrap(err)
	}
	err = json.Unmarshal(bytes, ptr)
	if err != nil {
		err = liberr.Wrap(err)
	}
	return
}

type Bucket struct {
	Model
	Name        string `gorm:"index"`
	Description string
	Path        string `gorm:"<-:create;uniqueIndex"`
	Expiration  *time.Time
}

func (m *Bucket) BeforeCreate(db *gorm.DB) (err error) {
	if m.Path == "" {
		uid := uuid.New()
		m.Path = path.Join(
			Settings.Hub.Bucket.Path,
			uid.String())
		err = os.MkdirAll(m.Path, 0777)
		if err != nil {
			err = liberr.Wrap(
				err,
				"path",
				m.Path)
		}
	}
	return
}

type BucketOwner struct {
	BucketID *uint `gorm:"index" ref:"bucket"`
	Bucket   *Bucket
}

func (m *BucketOwner) BeforeCreate(db *gorm.DB) (err error) {
	if !m.HasBucket() {
		b := &Bucket{}
		err = db.Create(b).Error
		m.SetBucket(&b.ID)
	}
	return
}

func (m *BucketOwner) SetBucket(id *uint) {
	m.BucketID = id
	m.Bucket = nil
}

func (m *BucketOwner) HasBucket() (b bool) {
	return m.BucketID != nil
}

type File struct {
	Model
	Name       string
	Encoding   string
	Path       string `gorm:"<-:create;uniqueIndex"`
	Expiration *time.Time
}

func (m *File) BeforeCreate(db *gorm.DB) (err error) {
	uid := uuid.New()
	m.Path = path.Join(
		Settings.Hub.Bucket.Path,
		".file",
		uid.String())
	err = os.MkdirAll(path.Dir(m.Path), 0777)
	if err != nil {
		err = liberr.Wrap(
			err,
			"path",
			m.Path)
	}
	return
}

type Task struct {
	Model
	BucketOwner
	Name          string `gorm:"index"`
	Kind          string
	Addon         string   `gorm:"index"`
	Extensions    []string `gorm:"type:json;serializer:json"`
	State         string   `gorm:"index"`
	Locator       string   `gorm:"index"`
	Priority      int
	Policy        TaskPolicy `gorm:"type:json;serializer:json"`
	TTL           TTL        `gorm:"type:json;serializer:json"`
	Data          json.Data  `gorm:"type:json;serializer:json"`
	Started       *time.Time
	Terminated    *time.Time
	Retained      bool        `gorm:"index"`
	Reaped        bool        `gorm:"index"`
	Errors        []TaskError `gorm:"type:json;serializer:json"`
	Events        []TaskEvent `gorm:"type:json;serializer:json"`
	Pod           string      `gorm:"index"`
	Retries       int
	Attached      []Attachment `gorm:"type:json;serializer:json" ref:"[]file"`
	Report        *TaskReport  `gorm:"constraint:OnDelete:CASCADE"`
	ApplicationID *uint        `gorm:"index"`
	Application   *Application
	PlatformID    *uint `gorm:"index"`
	Platform      *Platform
	TaskGroupID   *uint `gorm:"<-:create;index"`
	TaskGroup     *TaskGroup
	Tokens        []Token `gorm:"constraint:OnDelete:CASCADE"`
}

func (m *Task) BeforeCreate(db *gorm.DB) (err error) {
	err = m.BucketOwner.BeforeCreate(db)
	return
}

type TaskReport struct {
	Model
	Status    string
	Total     int
	Completed int
	Activity  []string     `gorm:"type:json;serializer:json"`
	Errors    []TaskError  `gorm:"type:json;serializer:json"`
	Attached  []Attachment `gorm:"type:json;serializer:json" ref:"[]file"`
	Result    json.Data    `gorm:"type:json;serializer:json"`
	TaskID    uint         `gorm:"<-:create;uniqueIndex"`
	Task      *Task
}

type TaskGroup struct {
	Model
	BucketOwner
	Name       string
	Mode       string
	Kind       string
	Addon      string
	Extensions []string `gorm:"type:json;serializer:json"`
	State      string
	Priority   int
	Policy     TaskPolicy `gorm:"type:json;serializer:json"`
	Data       json.Data  `gorm:"type:json;serializer:json"`
	List       []Task     `gorm:"type:json;serializer:json"`
	Tasks      []Task     `gorm:"constraint:OnDelete:CASCADE"`
}

// Proxy configuration.
// kind = (http|https)
type Proxy struct {
	Model
	Enabled    bool
	Kind       string `gorm:"uniqueIndex"`
	Host       string `gorm:"not null"`
	Port       int
	Excluded   []string `gorm:"type:json;serializer:json"`
	IdentityID *uint    `gorm:"index"`
	Identity   *Identity
}

// Identity represents and identity with a set of credentials.
type Identity struct {
	Model
	Kind         string `gorm:"index;not null"`
	Name         string `gorm:"index;unique;not null"`
	Default      bool
	Description  string
	User         string
	Password     string `secret:""`
	Key          string `secret:""`
	Settings     string `secret:""`
	CaCert       string
	Proxies      []Proxy           `gorm:"constraint:OnDelete:SET NULL"`
	Applications []Application     `gorm:"many2many:ApplicationIdentity;constraint:OnDelete:CASCADE"`
	Profiles     []AnalysisProfile `gorm:"constraint:OnDelete:SET NULL"`
}

type User struct {
	Model
	Subject  string  `gorm:"<-:create;uniqueIndex;not null"`
	Login    string  `gorm:"<-:create;uniqueIndex;not null"`
	Name     string  `gorm:""`
	Password string  `gorm:"not null" secret:"hashed"`
	Email    string  `gorm:"index;not null"`
	Roles    []Role  `gorm:"many2many:UserRole;constraint:OnDelete:CASCADE"`
	Tokens   []Token `gorm:"constraint:OnDelete:CASCADE"`
}

type ServiceAccount struct {
	Model
	Description string
	Name        string  `gorm:"<-:create;uniqueIndex;not null"`
	Subject     string  `gorm:"<-:create;uniqueIndex;not null"`
	Roles       []Role  `gorm:"many2many:ServiceAccountRole;constraint:OnDelete:CASCADE"`
	Tokens      []Token `gorm:"constraint:OnDelete:CASCADE"`
}

type Role struct {
	Model
	Name   string   `gorm:"uniqueIndex;not null"`
	Scopes []string `gorm:"type:json;serializer:json"`
}

//
// IdP
//

type IdpClient struct {
	Model
	Subject         string   `gorm:"<-:create;uniqueIndex;not null"`
	ClientId        string   `gorm:"<-:create;uniqueIndex;not null"`
	Secret          string   `gorm:"" secret:"hashed"`
	ApplicationType string   `gorm:"not null"`
	Grants          []string `gorm:"type:json;serializer:json"`
	RedirectURIs    []string `gorm:"type:json;serializer:json"`
	Scopes          []string `gorm:"type:json;serializer:json"`
	Tokens          []Token  `gorm:"constraint:OnDelete:CASCADE"`
}

type IdpIdentity struct {
	Model
	Kind    string `gorm:"<-:create;index;not null"`
	Issuer  string `gorm:"<-:create;not null"`
	Subject string `gorm:"<-:create;uniqueIndex;not null"`
	Login   string
	Name    string
	Email   string
	Scopes  []string `gorm:"type:json;serializer:json"`
	Tokens  []Token  `gorm:"constraint:OnDelete:CASCADE"`
	Grants  []Grant  `gorm:"constraint:OnDelete:CASCADE"`
}

type RsaKey struct {
	Model
	PEM string `gorm:"not null" secret:""`
}

type Grant struct {
	Model
	Kind            string `gorm:"<-:create;not null"`
	ClientId        string `gorm:"<-:create;index;not null"`
	AuthId          string `gorm:"<-:create;uniqueIndex;not null"`
	Subject         string `gorm:"<-:create;index"`
	RefreshToken    string `gorm:"uniqueIndex"` // digest
	IdpRefreshToken string `secret:""`
	AuthCode        string `gorm:"index"`
	Issued          time.Time
	Expiration      time.Time
	Scopes          []string     `gorm:"type:json;serializer:json"`
	UserID          *uint        `gorm:"index"`
	User            *User        `gorm:"constraint:OnDelete:CASCADE"`
	IdpIdentityID   *uint        `gorm:"index"`
	IdpIdentity     *IdpIdentity `gorm:"constraint:OnDelete:CASCADE"`
	IdpClientID     *uint        `gorm:"index"`
	IdpClient       *IdpClient   `gorm:"constraint:OnDelete:CASCADE"`
	Tokens          []Token      `gorm:"constraint:OnDelete:CASCADE"`
}

type Token struct {
	Model
	Description      string
	Kind             string          `gorm:"<-:create;not null"`
	AuthId           string          `gorm:"<-:create;uniqueIndex;not null"`
	Subject          string          `gorm:"<-:create;index"`
	Digest           string          `gorm:"<-:create;index"`
	Issued           time.Time       `gorm:"<-:create;not null"`
	Scopes           []string        `gorm:"type:json;serializer:json"`
	Expiration       time.Time       `gorm:"index"`
	GrantID          *uint           `gorm:"index"`
	Grant            *Grant          `gorm:"constraint:OnDelete:CASCADE"`
	UserID           *uint           `gorm:"index"`
	User             *User           `gorm:"constraint:OnDelete:CASCADE"`
	ServiceAccountID *uint           `gorm:"index"`
	ServiceAccount   *ServiceAccount `gorm:"constraint:OnDelete:CASCADE"`
	IdpIdentityID    *uint           `gorm:"index"`
	IdpIdentity      *IdpIdentity    `gorm:"constraint:OnDelete:CASCADE"`
	IdpClientID      *uint           `gorm:"index"`
	IdpClient        *IdpClient      `gorm:"constraint:OnDelete:CASCADE"`
	TaskID           *uint           `gorm:"index"`
	Task             *Task           `gorm:"constraint:OnDelete:CASCADE"`
}

//
// JSON Fields.
//

// Attachment file attachment.
type Attachment struct {
	ID       uint   `json:"id" binding:"required"`
	Name     string `json:"name,omitempty" yaml:",omitempty"`
	Activity int    `json:"activity,omitempty" yaml:",omitempty"`
}

// TaskError used in Task.Errors.
type TaskError struct {
	Severity    string `json:"severity"`
	Description string `json:"description"`
}

// TaskEvent task event.
type TaskEvent struct {
	Kind   string    `json:"kind"`
	Count  int       `json:"count"`
	Reason string    `json:"reason,omitempty" yaml:",omitempty"`
	Last   time.Time `json:"last"`
}

// TaskPolicy scheduling policy.
type TaskPolicy struct {
	Isolated bool `json:"isolated,omitempty" yaml:",omitempty"`
}

// TTL time-to-live.
type TTL struct {
	Created   int `json:"created,omitempty" yaml:",omitempty"`
	Pending   int `json:"pending,omitempty" yaml:",omitempty"`
	Running   int `json:"running,omitempty" yaml:",omitempty"`
	Succeeded int `json:"succeeded,omitempty" yaml:",omitempty"`
	Failed    int `json:"failed,omitempty" yaml:",omitempty"`
}
