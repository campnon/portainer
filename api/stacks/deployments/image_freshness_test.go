package deployments

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/internal/testhelpers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// imageCheckDeployer is a noop deployer that reports a fixed image freshness
// result and counts how many deployments it was asked to run
type imageCheckDeployer struct {
	noopDeployer
	outdated bool
	checkErr error
	checks   atomic.Int32
	deploys  atomic.Int32
	lastPull atomic.Bool
}

func (d *imageCheckDeployer) StackImagesOutdated(_ context.Context, _ *portainer.Stack, _ *portainer.Endpoint) (bool, error) {
	d.checks.Add(1)

	return d.outdated, d.checkErr
}

func (d *imageCheckDeployer) DeployComposeStack(_ context.Context, _ *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, _, forcePullImage, _ bool) error {
	d.deploys.Add(1)
	d.lastPull.Store(forcePullImage)

	return nil
}

func (d *imageCheckDeployer) DeploySwarmStack(_ context.Context, _ *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, _, pullImage bool) error {
	d.deploys.Add(1)
	d.lastPull.Store(pullImage)

	return nil
}

const unchangedHash = "sameHash"

// setupUnchangedGitStack creates a git stack whose stored commit hash matches
// the one the test git service returns, so no git change is detected
func setupUnchangedGitStack(t *testing.T, stackID portainer.StackID, stackType portainer.StackType, autoUpdate *portainer.AutoUpdateSettings) dataservices.DataStore {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, false, true)

	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1}))

	username := "user"
	require.NoError(t, store.User().Create(&portainer.User{Username: username, Role: portainer.AdministratorRole}))

	src := &portainer.Source{
		Type: portainer.SourceTypeGit,
		Git:  &gittypes.GitSource{URL: "url"},
	}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	wf := &portainer.Workflow{Artifacts: []portainer.Artifact{{
		StackID: stackID,
		Files:   []portainer.ArtifactFile{{SourceID: src.ID, Hash: unchangedHash}},
	}}}
	require.NoError(t, store.Workflow().Create(wf))

	require.NoError(t, store.Stack().Create(&portainer.Stack{
		ID:          stackID,
		Name:        "app",
		EndpointID:  1,
		ProjectPath: t.TempDir(),
		UpdatedBy:   username,
		WorkflowID:  wf.ID,
		Type:        stackType,
		AutoUpdate:  autoUpdate,
	}))

	return store
}

func Test_redeployWhenChanged_RePullImage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		stackType     portainer.StackType
		autoUpdate    *portainer.AutoUpdateSettings
		outdated      bool
		checkErr      error
		expectChecks  int32
		expectDeploys int32
	}{
		{
			name:          "compose: newer image is pulled and redeployed",
			stackType:     portainer.DockerComposeStack,
			autoUpdate:    &portainer.AutoUpdateSettings{ForcePullImage: true},
			outdated:      true,
			expectChecks:  1,
			expectDeploys: 1,
		},
		{
			name:          "swarm: newer image is pulled and redeployed",
			stackType:     portainer.DockerSwarmStack,
			autoUpdate:    &portainer.AutoUpdateSettings{ForcePullImage: true},
			outdated:      true,
			expectChecks:  1,
			expectDeploys: 1,
		},
		{
			name:          "images up to date: nothing is redeployed",
			stackType:     portainer.DockerComposeStack,
			autoUpdate:    &portainer.AutoUpdateSettings{ForcePullImage: true},
			outdated:      false,
			expectChecks:  1,
			expectDeploys: 0,
		},
		{
			name:          "option off: images are not checked",
			stackType:     portainer.DockerComposeStack,
			autoUpdate:    &portainer.AutoUpdateSettings{ForcePullImage: false},
			outdated:      true,
			expectChecks:  0,
			expectDeploys: 0,
		},
		{
			name:          "registry check fails: nothing is redeployed",
			stackType:     portainer.DockerComposeStack,
			autoUpdate:    &portainer.AutoUpdateSettings{ForcePullImage: true},
			checkErr:      errors.New("registry unreachable"),
			expectChecks:  1,
			expectDeploys: 0,
		},
		{
			name:          "force update already redeploys: images are not checked",
			stackType:     portainer.DockerComposeStack,
			autoUpdate:    &portainer.AutoUpdateSettings{ForcePullImage: true, ForceUpdate: true},
			expectChecks:  0,
			expectDeploys: 1,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Stack IDs must differ: redeploys are deduplicated per stack ID across the package
			stackID := portainer.StackID(1000 + i)
			store := setupUnchangedGitStack(t, stackID, tc.stackType, tc.autoUpdate)
			deployer := &imageCheckDeployer{outdated: tc.outdated, checkErr: tc.checkErr}

			err := RedeployWhenChanged(t.Context(), stackID, deployer, store, testhelpers.NewGitService(nil, unchangedHash), nil)
			require.NoError(t, err)

			assert.Equal(t, tc.expectChecks, deployer.checks.Load(), "image checks")
			assert.Equal(t, tc.expectDeploys, deployer.deploys.Load(), "deployments")

			if tc.expectDeploys > 0 {
				assert.True(t, deployer.lastPull.Load(), "the redeploy must pull images")
			}
		})
	}
}

func Test_rePullImageEnabled(t *testing.T) {
	t.Parallel()

	on := &portainer.AutoUpdateSettings{ForcePullImage: true}

	assert.False(t, rePullImageEnabled(&portainer.Stack{Type: portainer.DockerComposeStack}))
	assert.False(t, rePullImageEnabled(&portainer.Stack{Type: portainer.DockerComposeStack, AutoUpdate: &portainer.AutoUpdateSettings{}}))
	assert.True(t, rePullImageEnabled(&portainer.Stack{Type: portainer.DockerComposeStack, AutoUpdate: on}))
	assert.True(t, rePullImageEnabled(&portainer.Stack{Type: portainer.DockerSwarmStack, AutoUpdate: on}))
	assert.False(t, rePullImageEnabled(&portainer.Stack{Type: portainer.KubernetesStack, AutoUpdate: on}))
}
