package controller

import (
	"github.com/jortel/go-utils/logr"
	"github.com/konveyor/tackle2-hub/internal/controller/addon"
	"github.com/konveyor/tackle2-hub/internal/controller/client"
	"github.com/konveyor/tackle2-hub/internal/controller/idp"
	"github.com/konveyor/tackle2-hub/internal/controller/ldap"
	"github.com/konveyor/tackle2-hub/internal/controller/serviceaccount"
	"gorm.io/gorm"
	k8slgr "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

var (
	Log = logr.WithName("controller")
)

func init() {
	k8slgr.SetLogger(Log)
}

// Add the controllers.
func Add(mgr manager.Manager, db *gorm.DB) (err error) {
	err = addon.Add(mgr, db)
	if err != nil {
		return
	}
	err = idp.Add(mgr, db)
	if err != nil {
		return
	}
	err = ldap.Add(mgr, db)
	if err != nil {
		return
	}
	err = client.Add(mgr, db)
	if err != nil {
		return
	}
	err = serviceaccount.Add(mgr, db)
	if err != nil {
		return
	}
	return
}
