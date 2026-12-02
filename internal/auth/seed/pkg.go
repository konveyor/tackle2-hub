package seed

const (
	ADMIN = "admin"
)

// Role use to read roles.yaml.
type Role struct {
	ID        uint   `yaml:"id"`
	Name      string `yaml:"role"`
	Resources []struct {
		Name  string   `yaml:"name"`
		Verbs []string `yaml:"verbs"`
	} `yaml:"resources"`
}

// User used to read users.yaml.
type User struct {
	ID       uint     `yaml:"id"`
	Login    string   `yaml:"login"`
	Password string   `yaml:"password"`
	Roles    []string `yaml:"roles"`
}

// ServiceAccount defines a desired service account.
// Used to read serviceaccounts.yaml and to represent those defined by CR.
type ServiceAccount struct {
	ID          uint     `yaml:"id"`
	Description string   `yaml:"description"`
	Name        string   `yaml:"name"`
	Roles       []string `yaml:"roles"`
}
