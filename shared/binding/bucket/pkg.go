package bucket

import (
	pathlib "path"

	"github.com/konveyor/tackle2-hub/shared/api"
	"github.com/konveyor/tackle2-hub/shared/binding/client"
)

func New(client client.RestClient) (h Bucket) {
	h = Bucket{client: client}
	return
}

func NewContent(client client.RestClient, root string) (h Content) {
	h = Content{
		client: client,
		root:   root,
	}
	return
}

// Bucket API.
type Bucket struct {
	client client.RestClient
}

// Create a Bucket.
func (h Bucket) Create(r *api.Bucket) (err error) {
	err = h.client.Post(api.BucketsRoute, r)
	return
}

// Get a bucket.
func (h Bucket) Get(id uint) (r *api.Bucket, err error) {
	r = &api.Bucket{}
	path := client.Path(api.BucketRoute).Inject(client.Params{api.ID: id})
	err = h.client.Get(path, r)
	return
}

// List buckets.
func (h Bucket) List() (list []api.Bucket, err error) {
	list = []api.Bucket{}
	err = h.client.Get(api.BucketsRoute, &list)
	return
}

// Find buckets with filter.
func (h Bucket) Find(filter client.Filter) (list []api.Bucket, err error) {
	list = []api.Bucket{}
	err = h.client.Get(api.BucketsRoute, &list, filter.Param())
	return
}

// Update a bucket.
// The name and description are updated. The expiration is
// recalculated as now + lifespan (hours). A lifespan of 0 releases
// the bucket for reaping.
func (h Bucket) Update(r *api.Bucket) (err error) {
	path := client.Path(api.BucketRoute).Inject(client.Params{api.ID: r.ID})
	err = h.client.Put(path, r)
	return
}

// Delete a bucket.
func (h Bucket) Delete(id uint) (err error) {
	path := client.Path(api.BucketRoute).Inject(client.Params{api.ID: id})
	err = h.client.Delete(path)
	return
}

// Content returns content API.
// Deprecated.  Use Selected().
func (h Bucket) Content(id uint) (b Content) {
	selected := h.Select(id)
	b = selected.Content
	return
}

// Select returns the API for the selected bucket.
func (h Bucket) Select(id uint) (h2 *Selected) {
	h2 = &Selected{}
	root := client.Path(api.BucketRoute).
		Inject(client.Params{
			api.Wildcard: "",
			api.ID:       id,
		})
	h2.Content = NewContent(h.client, root)
	return
}

// Selected bucket API.
type Selected struct {
	Content Content
}

// Content API.
type Content struct {
	client client.RestClient
	root   string
}

// Get reads from the bucket.
// The source (root) is relative to the bucket root.
func (h Content) Get(source, destination string) (err error) {
	err = h.client.BucketGet(pathlib.Join(h.root, source), destination)
	return
}

// Put writes to the bucket.
// The destination (root) is relative to the bucket root.
func (h Content) Put(source, destination string) (err error) {
	err = h.client.BucketPut(source, pathlib.Join(h.root, destination))
	return
}

// Append appends the buffer to the file at the destination.
// The destination is relative to the bucket root. The file is
// created as needed.
func (h Content) Append(buffer []byte, destination string) (err error) {
	err = h.client.FilePatch(pathlib.Join(h.root, destination), buffer)
	return
}

// Delete deletes content at the specified root.
// The source is relative to the bucket root.
func (h Content) Delete(path string) (err error) {
	err = h.client.Delete(pathlib.Join(h.root, path))
	return
}
