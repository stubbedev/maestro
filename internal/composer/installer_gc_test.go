package composer

import (
	"testing"

	"github.com/stubbedev/maestro/internal/config"
	"github.com/stubbedev/maestro/internal/locker"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/util"
)

func failingInstaller(t *testing.T) *Installer {
	t.Helper()
	out := newBufferIO(t)
	repositoryManager := repository.NewRepositoryManager(out, config.New(false, ""), nil, nil, nil)
	localRepo, err := repository.NewInstalledArrayRepository(nil)
	if err != nil {
		t.Fatal(err)
	}
	repositoryManager.SetLocalRepository(localRepo)
	installationManager := &installationManagerMock{}
	l, err := locker.New(out, &lockFileMock{}, installationManager, "{}", nil)
	if err != nil {
		t.Fatal(err)
	}
	installer, err := NewInstaller(InstallerDeps{
		IO:                  out,
		Config:              installerTestConfig{},
		Package:             pkg.NewRootPackage("a/a", normalizeVersion(t, "1.0.0"), "1.0.0"),
		RepositoryManager:   repositoryManager,
		Locker:              l,
		InstallationManager: installationManager,
		EventDispatcher:     eventDispatcherMock{},
		AutoloadGenerator:   autoloadGeneratorMock{},
		Runtime:             testRuntime(t, 0),
	})
	if err != nil {
		t.Fatal(err)
	}

	return installer.SetUpdate(true).SetUpdateMirrors(true).SetUpdateAllowList([]string{"b/b"})
}

func TestInstaller_RunRestoresGCAfterFailure(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		util.SetPHPGC(enabled)
		if _, err := failingInstaller(t).Run(); err == nil {
			t.Fatal("Run with updateMirrors and updateAllowList succeeded")
		}
		if got, touched := util.PHPGC(); got != enabled || !touched {
			t.Errorf("gc enabled before a failed run = %v, after = %v (touched %v)", enabled, got, touched)
		}
	}
	util.SetPHPGC(true)
}
