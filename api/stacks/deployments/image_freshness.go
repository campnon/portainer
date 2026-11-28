package deployments

import (
	"context"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/api/docker/images"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/pkg/errors"
)

// StackImageChecker is implemented by deployers that can tell whether the
// images a stack is currently running have newer versions in their registry
type StackImageChecker interface {
	StackImagesOutdated(ctx context.Context, stack *portainer.Stack, endpoint *portainer.Endpoint) (bool, error)
}

// rePullImageEnabled reports whether the stack asks for its images to be
// re-pulled on webhook or polling redeploys
func rePullImageEnabled(stack *portainer.Stack) bool {
	return stack.AutoUpdate != nil &&
		stack.AutoUpdate.ForcePullImage &&
		(stack.Type == portainer.DockerComposeStack || stack.Type == portainer.DockerSwarmStack)
}

// stackLabelKey returns the container label Docker uses to tag containers with their stack name
func stackLabelKey(stackType portainer.StackType) string {
	if stackType == portainer.DockerSwarmStack {
		return consts.SwarmStackNameLabel
	}

	return consts.ComposeStackNameLabel
}

// StackImagesOutdated compares the digest of each running container's image
// with the digest its tag (or "latest" when no tag is set) currently resolves to
// in the registry, and returns true when at least one of them differs
func (d *stackDeployer) StackImagesOutdated(ctx context.Context, stack *portainer.Stack, endpoint *portainer.Endpoint) (bool, error) {
	if d.ClientFactory == nil {
		return false, errors.New("no docker client factory available")
	}

	cli, err := d.ClientFactory.CreateClient(endpoint, "", nil)
	if err != nil {
		return false, errors.WithMessage(err, "unable to create a docker client")
	}
	defer cli.Close()

	labelKey := stackLabelKey(stack.Type)

	running, err := cli.ContainerList(ctx, container.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", labelKey)),
	})
	if err != nil {
		return false, errors.WithMessage(err, "unable to list the stack containers")
	}

	stackContainers := make([]container.Summary, 0, len(running))
	for _, c := range running {
		if strings.EqualFold(c.Labels[labelKey], stack.Name) {
			stackContainers = append(stackContainers, c)
		}
	}

	if len(stackContainers) == 0 {
		return false, nil
	}

	digestClient := images.NewClientWithRegistry(images.NewRegistryClient(d.dataStore), d.ClientFactory)

	switch digestClient.ContainersImageStatus(ctx, stackContainers, endpoint) {
	case images.Outdated:
		return true, nil
	case images.Error:
		return false, errors.New("unable to compare the stack images with their registry")
	default:
		return false, nil
	}
}
