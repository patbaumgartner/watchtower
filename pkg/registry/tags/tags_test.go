package tags_test

import (
	"testing"
	"time"

	"github.com/moby/moby/api/types/image"
	. "github.com/onsi/ginkgo"
	. "github.com/onsi/gomega"
	"github.com/patbaumgartner/watchtower/internal/actions/mocks"
	"github.com/patbaumgartner/watchtower/pkg/registry/tags"
)

func TestTags(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Tags Suite")
}

var _ = Describe("the tags module", func() {
	Describe("BuildTagsURL", func() {
		It("should return a valid url given a fully qualified image", func() {
			imageRef := "ghcr.io/patbaumgartner/watchtower:mytag"
			expected := "https://ghcr.io/v2/patbaumgartner/watchtower/tags/list?n=1000"

			URL, err := buildMockContainerTagsURL(imageRef)
			Expect(err).NotTo(HaveOccurred())
			Expect(URL).To(Equal(expected))
		})
		It("should assume Docker Hub for image refs with no explicit registry", func() {
			imageRef := "patbaumgartner/watchtower:latest"
			expected := "https://index.docker.io/v2/patbaumgartner/watchtower/tags/list?n=1000"

			URL, err := buildMockContainerTagsURL(imageRef)
			Expect(err).NotTo(HaveOccurred())
			Expect(URL).To(Equal(expected))
		})
		It("should assume latest for image refs with no explicit tag", func() {
			imageRef := "patbaumgartner/watchtower"
			expected := "https://index.docker.io/v2/patbaumgartner/watchtower/tags/list?n=1000"

			URL, err := buildMockContainerTagsURL(imageRef)
			Expect(err).NotTo(HaveOccurred())
			Expect(URL).To(Equal(expected))
		})
		It("should not prepend library/ for single-part container names in registries other than Docker Hub", func() {
			imageRef := "docker-registry.domain/imagename:latest"
			expected := "https://docker-registry.domain/v2/imagename/tags/list?n=1000"

			URL, err := buildMockContainerTagsURL(imageRef)
			Expect(err).NotTo(HaveOccurred())
			Expect(URL).To(Equal(expected))
		})
		It("should throw an error on pinned images", func() {
			imageRef := "docker-registry.domain/imagename@sha256:daf7034c5c89775afe3008393ae033529913548243b84926931d7c84398ecda7"
			URL, err := buildMockContainerTagsURL(imageRef)
			Expect(err).To(HaveOccurred())
			Expect(URL).To(BeEmpty())
		})
	})
})

func buildMockContainerTagsURL(imageRef string) (string, error) {
	imageInfo := image.InspectResponse{
		RepoTags: []string{
			imageRef,
		},
	}
	mockID := "mock-id"
	mockName := "mock-container"
	mockCreated := time.Now()
	mock := mocks.CreateMockContainerWithImageInfo(mockID, mockName, imageRef, mockCreated, imageInfo)

	return tags.BuildTagsURL(mock)
}
