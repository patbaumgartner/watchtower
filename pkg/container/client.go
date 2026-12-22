package container

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	sdkClient "github.com/moby/moby/client"
	log "github.com/sirupsen/logrus"

	"github.com/patbaumgartner/watchtower/internal/dockercompat"
	"github.com/patbaumgartner/watchtower/pkg/registry"
	"github.com/patbaumgartner/watchtower/pkg/registry/digest"
	"github.com/patbaumgartner/watchtower/pkg/registry/tags"
	t "github.com/patbaumgartner/watchtower/pkg/types"
)

const (
	defaultStopSignal = "SIGTERM"
	maxHookOutput     = 1 << 20
)

// A Client is the interface through which watchtower interacts with the
// Docker API.
type Client interface {
	ListContainers(t.Filter) ([]t.Container, error)
	GetContainer(containerID t.ContainerID) (t.Container, error)
	StopContainer(t.Container, time.Duration) error
	StartContainer(t.Container) (t.ContainerID, error)
	RenameContainer(t.Container, string) error
	IsContainerStale(t.Container, t.UpdateParams) (stale bool, latestImage t.ImageID, err error)
	ExecuteCommand(containerID t.ContainerID, command string, timeout int) (SkipUpdate bool, err error)
	RemoveImageByID(t.ImageID) error
	WarnOnHeadPullFailed(container t.Container) bool
}

// NewClient returns a new Client instance which can be used to interact with
// the Docker API.
// The client reads its configuration from the following environment variables:
//   - DOCKER_HOST			the docker-engine host to send api requests to
//   - DOCKER_TLS_VERIFY		whether to verify tls certificates
//   - DOCKER_API_VERSION	the minimum docker api version to work with
func NewClient(opts ClientOptions) Client {
	cli, err := sdkClient.New(sdkClient.FromEnv)

	if err != nil {
		log.Fatalf("Error instantiating Docker client: %s", err)
	}

	return dockerClient{
		api:           cli,
		ClientOptions: opts,
	}
}

// ClientOptions contains the options for how the docker client wrapper should behave
type ClientOptions struct {
	RemoveVolumes     bool
	IncludeStopped    bool
	ReviveStopped     bool
	IncludeRestarting bool
	WarnOnHeadFailed  WarningStrategy
}

// WarningStrategy is a value determining when to show warnings
type WarningStrategy string

const (
	// WarnAlways warns whenever the problem occurs
	WarnAlways WarningStrategy = "always"
	// WarnNever never warns when the problem occurs
	WarnNever WarningStrategy = "never"
	// WarnAuto skips warning when the problem was expected
	WarnAuto WarningStrategy = "auto"
)

type dockerClient struct {
	api sdkClient.APIClient
	ClientOptions
}

func (client dockerClient) WarnOnHeadPullFailed(container t.Container) bool {
	if client.WarnOnHeadFailed == WarnAlways {
		return true
	}
	if client.WarnOnHeadFailed == WarnNever {
		return false
	}

	return registry.WarnOnAPIConsumption(container)
}

func (client dockerClient) ListContainers(fn t.Filter) ([]t.Container, error) {
	cs := []t.Container{}
	bg := context.Background()

	if client.IncludeStopped && client.IncludeRestarting {
		log.Debug("Retrieving running, stopped, restarting and exited containers")
	} else if client.IncludeStopped {
		log.Debug("Retrieving running, stopped and exited containers")
	} else if client.IncludeRestarting {
		log.Debug("Retrieving running and restarting containers")
	} else {
		log.Debug("Retrieving running containers")
	}

	filter := client.createListFilter()
	containers, err := client.api.ContainerList(
		bg,
		sdkClient.ContainerListOptions{
			Filters: filter,
		})

	if err != nil {
		return nil, err
	}

	for _, runningContainer := range containers.Items {

		c, err := client.GetContainer(t.ContainerID(runningContainer.ID))
		if err != nil {
			return nil, err
		}

		if fn(c) {
			cs = append(cs, c)
		}
	}

	return cs, nil
}

func (client dockerClient) createListFilter() sdkClient.Filters {
	filterArgs := make(sdkClient.Filters)
	filterArgs.Add("status", "running")

	if client.IncludeStopped {
		filterArgs.Add("status", "created")
		filterArgs.Add("status", "exited")
	}

	if client.IncludeRestarting {
		filterArgs.Add("status", "restarting")
	}

	return filterArgs
}

func (client dockerClient) GetContainer(containerID t.ContainerID) (t.Container, error) {
	bg := context.Background()

	containerResult, err := client.api.ContainerInspect(bg, string(containerID), sdkClient.ContainerInspectOptions{})
	if err != nil {
		return &Container{}, err
	}
	containerInfo := containerResult.Container
	legacyConfig, err := decodeLegacyContainerConfig(containerResult.Raw)
	if err != nil {
		return &Container{}, fmt.Errorf("failed to decode compatibility fields for container %s: %w", containerID, err)
	}
	result := &Container{containerInfo: &containerInfo, legacyConfig: legacyConfig}

	netType, netContainerId, found := strings.Cut(string(containerInfo.HostConfig.NetworkMode), ":")
	if found && netType == "container" {
		parentContainer, err := client.api.ContainerInspect(bg, netContainerId, sdkClient.ContainerInspectOptions{})
		if err != nil {
			log.WithFields(map[string]interface{}{
				"container":         containerInfo.Name,
				"error":             err,
				"network-container": netContainerId,
			}).Warnf("Unable to resolve network container: %v", err)

		} else {
			// Replace the container ID with a container name to allow it to reference the re-created network container
			containerInfo.HostConfig.NetworkMode = container.NetworkMode(fmt.Sprintf("container:%s", parentContainer.Container.Name))
		}
	}

	imageInfo, err := client.api.ImageInspect(bg, containerInfo.Image)
	if err != nil {
		log.Warnf("Failed to retrieve container image info: %v", err)
		return result, nil
	}

	result.imageInfo = &imageInfo.InspectResponse
	return result, nil
}

func (client dockerClient) StopContainer(c t.Container, timeout time.Duration) error {
	bg := context.Background()
	signal := c.StopSignal()
	if signal == "" {
		signal = defaultStopSignal
	}

	idStr := string(c.ID())
	shortID := c.ID().ShortID()

	if c.IsRunning() {
		log.Infof("Stopping %s (%s) with %s", c.Name(), shortID, signal)
		if _, err := client.api.ContainerKill(bg, idStr, sdkClient.ContainerKillOptions{Signal: signal}); err != nil {
			return err
		}
	}

	if err := client.waitForStopOrTimeout(c, timeout); err != nil {
		log.WithError(err).Debugf("Failed to check whether container %s stopped; removing it anyway", shortID)
	}

	if c.ContainerInfo().HostConfig.AutoRemove {
		log.Debugf("AutoRemove container %s, skipping ContainerRemove call.", shortID)
	} else {
		log.Debugf("Removing container %s", shortID)

		if _, err := client.api.ContainerRemove(bg, idStr, sdkClient.ContainerRemoveOptions{Force: true, RemoveVolumes: client.RemoveVolumes}); err != nil {
			if cerrdefs.IsNotFound(err) {
				log.Debugf("Container %s not found, skipping removal.", shortID)
				return nil
			}
			return err
		}
	}

	// Wait for container to be removed. In this case an error is a good thing
	if err := client.waitForStopOrTimeout(c, timeout); err == nil {
		return fmt.Errorf("container %s (%s) could not be removed", c.Name(), shortID)
	}

	return nil
}

func (client dockerClient) GetNetworkConfig(c t.Container) *network.NetworkingConfig {
	config := &network.NetworkingConfig{
		EndpointsConfig: make(map[string]*network.EndpointSettings, len(c.ContainerInfo().NetworkSettings.Networks)),
	}

	for name, endpoint := range c.ContainerInfo().NetworkSettings.Networks {
		ep := *endpoint
		aliases := make([]string, 0, len(ep.Aliases))
		cidAlias := c.ID().ShortID()

		// Remove the old container ID alias from the network aliases, as it would accumulate across updates otherwise
		for _, alias := range ep.Aliases {
			if alias == cidAlias {
				continue
			}
			aliases = append(aliases, alias)
		}

		ep.Aliases = aliases
		// API <1.44 supports only the legacy container-wide MAC in Config.
		// Endpoint values are generated operational data or unsupported per-network settings.
		if c.IsWatchtower() || !dockercompat.Supports("1.44") {
			ep.MacAddress = nil
		}
		config.EndpointsConfig[name] = &ep
	}
	return config
}

func (client dockerClient) StartContainer(c t.Container) (t.ContainerID, error) {
	bg := context.Background()
	config := c.GetCreateConfig()
	hostConfig := c.GetCreateHostConfig()
	networkConfig := client.GetNetworkConfig(c)

	// simpleNetworkConfig is a networkConfig with only 1 network.
	// see: https://github.com/docker/docker/issues/29265
	simpleNetworkConfig := func() *network.NetworkingConfig {
		oneEndpoint := make(map[string]*network.EndpointSettings)
		for k, v := range networkConfig.EndpointsConfig {
			oneEndpoint[k] = v
			// we only need 1
			break
		}
		return &network.NetworkingConfig{EndpointsConfig: oneEndpoint}
	}()

	name := c.Name()

	log.Infof("Creating %s", name)

	createdContainer, err := client.api.ContainerCreate(bg, sdkClient.ContainerCreateOptions{
		Config:           config,
		HostConfig:       hostConfig,
		NetworkingConfig: simpleNetworkConfig,
		Name:             name,
	})
	if err != nil {
		return "", err
	}

	if !(hostConfig.NetworkMode.IsHost()) {

		// The new container is unusable if its networks cannot be configured; remove it so the
		// name is freed and the next update attempt starts from a clean slate.
		failCreated := func(cause error) error {
			shortID := t.ContainerID(createdContainer.ID).ShortID()
			if _, rmErr := client.api.ContainerRemove(bg, createdContainer.ID, sdkClient.ContainerRemoveOptions{Force: true}); rmErr != nil {
				log.WithError(rmErr).Warnf("Failed to remove partially created container %s (%s)", name, shortID)
				return fmt.Errorf("new container %s (%s) was created but not started: %w; removing it failed, remove it manually before the next update", name, shortID, cause)
			}
			return fmt.Errorf("new container %s (%s) could not be configured and was removed: %w", name, shortID, cause)
		}

		for k := range simpleNetworkConfig.EndpointsConfig {
			_, err = client.api.NetworkDisconnect(bg, k, sdkClient.NetworkDisconnectOptions{
				Container: createdContainer.ID,
				Force:     true,
			})
			if err != nil {
				return "", failCreated(fmt.Errorf("disconnecting network %q failed: %w", k, err))
			}
		}

		for k, v := range networkConfig.EndpointsConfig {
			_, err = client.api.NetworkConnect(bg, k, sdkClient.NetworkConnectOptions{
				Container:      createdContainer.ID,
				EndpointConfig: v,
			})
			if err != nil {
				return "", failCreated(fmt.Errorf("connecting network %q failed: %w", k, err))
			}
		}

	}

	createdContainerID := t.ContainerID(createdContainer.ID)
	if !c.IsRunning() && !client.ReviveStopped {
		return createdContainerID, nil
	}

	return createdContainerID, client.doStartContainer(bg, c, createdContainer)

}

func (client dockerClient) doStartContainer(bg context.Context, c t.Container, creation sdkClient.ContainerCreateResult) error {
	name := c.Name()

	log.Debugf("Starting container %s (%s)", name, t.ContainerID(creation.ID).ShortID())
	_, err := client.api.ContainerStart(bg, creation.ID, sdkClient.ContainerStartOptions{})
	if err != nil {
		return err
	}
	return nil
}

func (client dockerClient) RenameContainer(c t.Container, newName string) error {
	bg := context.Background()
	log.Debugf("Renaming container %s (%s) to %s", c.Name(), c.ID().ShortID(), newName)
	_, err := client.api.ContainerRename(bg, string(c.ID()), sdkClient.ContainerRenameOptions{NewName: newName})
	return err
}

func (client dockerClient) IsContainerStale(container t.Container, params t.UpdateParams) (stale bool, latestImage t.ImageID, err error) {
	ctx := context.Background()

	if container.IsNoPull(params) {
		log.Debugf("Skipping image pull.")
	} else {
		if params.UpdateWithinLine {
			client.resolveTagWithinLine(container)
		}
		if err := client.PullImage(ctx, container); err != nil {
			return false, container.SafeImageID(), err
		}
	}

	return client.HasNewImage(ctx, container)
}

// resolveTagWithinLine records the newest patch release within the container's
// pinned major.minor line as the effective image reference for this session,
// when one exists. Any failure falls back to the configured tag, preserving
// the historical digest-comparison behavior.
func (client dockerClient) resolveTagWithinLine(container t.Container) {
	opts, err := registry.GetPullOptions(container.ImageName())
	if err != nil {
		log.WithError(err).Debug("Could not load pull options for tag-line resolution")
		return
	}

	resolved, err := resolveUpdateTag(container, opts.RegistryAuth, tags.ListTags)
	if err != nil {
		log.WithError(err).Debug("Tag-line resolution failed; using the configured tag")
		return
	}
	if resolved == "" {
		return
	}

	target, ok := container.(*Container)
	if !ok {
		log.Debugf("Container %s cannot record a resolved image reference", container.Name())
		return
	}
	target.resolvedImage = resolved
	log.Debugf("Resolved newer tag for %s: %s", container.Name(), resolved)
}

func (client dockerClient) HasNewImage(ctx context.Context, container t.Container) (hasNew bool, latestImage t.ImageID, err error) {
	currentImageID := t.ImageID(container.ContainerInfo().Image)
	imageName := container.ImageName()

	newImageInfo, err := client.api.ImageInspect(ctx, imageName)
	if err != nil {
		if resolvedTagNotPulled(container, err) {
			// Tag-line resolution picked a newer tag, but the pull was skipped
			// because the remote digest matched the running image: the resolved
			// tag was never tagged locally and there is no actual update.
			log.Debugf("Resolved tag %s was not pulled (digest match); no new image for %s", imageName, container.Name())
			return false, currentImageID, nil
		}
		return false, currentImageID, err
	}

	newImageID := t.ImageID(newImageInfo.ID)
	if newImageID == currentImageID {
		log.Debugf("No new images found for %s", container.Name())
		return false, currentImageID, nil
	}

	log.Infof("Found new %s image (%s)", imageName, newImageID.ShortID())
	return true, newImageID, nil
}

// resolvedTagNotPulled reports whether err means "the tag-line-resolved image
// is simply not present locally". That can only happen when PullImage skipped
// the pull because the resolved tag's remote digest matched the running
// image, i.e. there is no update; any other missing image is a real error.
func resolvedTagNotPulled(container t.Container, err error) bool {
	if err == nil || !cerrdefs.IsNotFound(err) {
		return false
	}
	c, ok := container.(*Container)
	return ok && c.resolvedImage != ""
}

// PullImage pulls the latest image for the supplied container, optionally skipping if it's digest can be confirmed
// to match the one that the registry reports via a HEAD request
func (client dockerClient) PullImage(ctx context.Context, container t.Container) error {
	containerName := container.Name()
	imageName := container.ImageName()

	fields := log.Fields{
		"image":     imageName,
		"container": containerName,
	}

	if strings.HasPrefix(imageName, "sha256:") {
		return fmt.Errorf("container uses a pinned image, and cannot be updated by watchtower")
	}

	log.WithFields(fields).Debugf("Trying to load authentication credentials.")
	opts, err := registry.GetPullOptions(imageName)
	if err != nil {
		log.Debugf("Error loading authentication credentials %s", err)
		return err
	}
	if opts.RegistryAuth != "" {
		log.Debug("Credentials loaded")
	}

	log.WithFields(fields).Debugf("Checking if pull is needed")

	if match, err := digest.CompareDigest(container, opts.RegistryAuth); err != nil {
		headLevel := log.DebugLevel
		if client.WarnOnHeadPullFailed(container) {
			headLevel = log.WarnLevel
		}
		log.WithFields(fields).Logf(headLevel, "Could not do a head request for %q, falling back to regular pull.", imageName)
		log.WithFields(fields).Log(headLevel, "Reason: ", err)
	} else if match {
		log.Debug("No pull needed. Skipping image.")
		return nil
	} else {
		log.Debug("Digests did not match, doing a pull.")
	}

	log.WithFields(fields).Debugf("Pulling image")

	response, err := client.api.ImagePull(ctx, imageName, opts)
	if err != nil {
		log.Debugf("Error pulling image %s, %s", imageName, err)
		return err
	}

	defer response.Close()
	// the pull request will be aborted prematurely unless the response is read
	if _, err = io.Copy(io.Discard, response); err != nil {
		log.Error(err)
		return err
	}
	return nil
}

func (client dockerClient) RemoveImageByID(id t.ImageID) error {
	log.Infof("Removing image %s", id.ShortID())

	result, err := client.api.ImageRemove(
		context.Background(),
		string(id),
		sdkClient.ImageRemoveOptions{
			Force: true,
		})

	if log.IsLevelEnabled(log.DebugLevel) {
		deleted := strings.Builder{}
		untagged := strings.Builder{}
		for _, item := range result.Items {
			if item.Deleted != "" {
				if deleted.Len() > 0 {
					deleted.WriteString(`, `)
				}
				deleted.WriteString(t.ImageID(item.Deleted).ShortID())
			}
			if item.Untagged != "" {
				if untagged.Len() > 0 {
					untagged.WriteString(`, `)
				}
				untagged.WriteString(t.ImageID(item.Untagged).ShortID())
			}
		}
		fields := log.Fields{`deleted`: deleted.String(), `untagged`: untagged.String()}
		log.WithFields(fields).Debug("Image removal completed")
	}

	return err
}

func (client dockerClient) ExecuteCommand(containerID t.ContainerID, command string, timeout int) (SkipUpdate bool, err error) {
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Minute)
		defer cancel()
	}
	clog := log.WithField("containerID", containerID)

	// Create the exec
	execConfig := sdkClient.ExecCreateOptions{
		TTY: true,
		Cmd: []string{"sh", "-c", command},
	}

	exec, err := client.api.ExecCreate(ctx, string(containerID), execConfig)
	if err != nil {
		return false, err
	}

	response, err := client.api.ExecAttach(ctx, exec.ID, sdkClient.ExecAttachOptions{
		TTY: true,
	})
	if err != nil {
		clog.Errorf("Failed to execute lifecycle command: %v", err)
		return false, err
	}
	defer response.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			response.Close()
		case <-done:
		}
	}()

	outputBytes, err := io.ReadAll(io.LimitReader(response.Reader, maxHookOutput+1))
	if err != nil {
		return false, err
	}
	if len(outputBytes) > maxHookOutput {
		outputBytes = outputBytes[:maxHookOutput]
		clog.Warnf("Lifecycle command output exceeded %d bytes and was truncated", maxHookOutput)
		if _, err := io.Copy(io.Discard, response.Reader); err != nil {
			return false, err
		}
	}
	output := strings.TrimSpace(string(outputBytes))

	// Inspect the exec to get the exit code and print a message if the
	// exit code is not success.
	skipUpdate, err := client.waitForExecOrTimeout(ctx, exec.ID, output, 0)
	if err != nil {
		return true, err
	}

	return skipUpdate, nil
}

func (client dockerClient) waitForExecOrTimeout(bg context.Context, ID string, execOutput string, timeout int) (SkipUpdate bool, err error) {
	const ExTempFail = 75
	var ctx context.Context
	var cancel context.CancelFunc

	if timeout > 0 {
		ctx, cancel = context.WithTimeout(bg, time.Duration(timeout)*time.Minute)
		defer cancel()
	} else {
		ctx = bg
	}

	for {
		execInspect, err := client.api.ExecInspect(ctx, ID, sdkClient.ExecInspectOptions{})

		//goland:noinspection GoNilness
		log.WithFields(log.Fields{
			"exit-code":    execInspect.ExitCode,
			"exec-id":      execInspect.ID,
			"running":      execInspect.Running,
			"container-id": execInspect.ContainerID,
		}).Debug("Awaiting timeout or completion")

		if err != nil {
			return false, err
		}
		if execInspect.Running {
			time.Sleep(1 * time.Second)
			continue
		}
		if len(execOutput) > 0 {
			log.Infof("Command output:\n%v", execOutput)
		}

		if execInspect.ExitCode == ExTempFail {
			return true, nil
		}

		if execInspect.ExitCode > 0 {
			return false, fmt.Errorf("command exited with code %v  %s", execInspect.ExitCode, execOutput)
		}
		break
	}
	return false, nil
}

func (client dockerClient) waitForStopOrTimeout(c t.Container, waitTime time.Duration) error {
	bg := context.Background()
	timeout := time.After(waitTime)

	for {
		select {
		case <-timeout:
			return nil
		default:
			if ci, err := client.api.ContainerInspect(bg, string(c.ID()), sdkClient.ContainerInspectOptions{}); err != nil {
				return err
			} else if !ci.Container.State.Running {
				return nil
			}
		}
		time.Sleep(1 * time.Second)
	}
}
