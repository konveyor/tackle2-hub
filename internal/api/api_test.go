package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/konveyor/tackle2-hub/internal/jsd"
	"github.com/konveyor/tackle2-hub/internal/k8s/simulator"
	"github.com/konveyor/tackle2-hub/shared/api"
	"github.com/onsi/gomega"
	"gopkg.in/yaml.v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestAccepted(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	h := BaseHandler{}
	ctx := &gin.Context{
		Request: &http.Request{
			Header: http.Header{},
		},
	}
	// plain
	ctx.Request.Header[Accept] = []string{"a/b"}
	g.Expect(h.Accepted(ctx, "a/b")).To(gomega.BeTrue())
	ctx.Request.Header[Accept] = []string{"a/b"}
	g.Expect(h.Accepted(ctx, "x/y")).To(gomega.BeFalse())
	// Empty.
	ctx.Request.Header[Accept] = []string{""}
	g.Expect(h.Accepted(ctx, "x/y")).To(gomega.BeFalse())
	ctx.Request.Header[Accept] = []string{"a/b"}
	g.Expect(h.Accepted(ctx, "")).To(gomega.BeFalse())
	// Multiple with spaces.
	ctx.Request.Header[Accept] = []string{"x/y, a/b, c/d"}
	g.Expect(h.Accepted(ctx, "a/b")).To(gomega.BeTrue())
	// Multiple and parameters.
	ctx.Request.Header[Accept] = []string{"x/y,a/b;q=1.0"}
	g.Expect(h.Accepted(ctx, "a/b")).To(gomega.BeTrue())
}

func TestFactKey(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	key := FactKey("key")
	g.Expect(key.Source()).To(gomega.Equal(""))
	g.Expect(key.Name()).To(gomega.Equal("key"))

	key = FactKey("test:key")
	g.Expect(key.Source()).To(gomega.Equal("test"))
	g.Expect(key.Name()).To(gomega.Equal("key"))

	key = FactKey(":key")
	g.Expect(key.Source()).To(gomega.Equal(""))
	g.Expect(key.Name()).To(gomega.Equal("key"))

	key = FactKey("test:")
	g.Expect(key.Source()).To(gomega.Equal("test"))
	g.Expect(key.Name()).To(gomega.Equal(""))

	key = FactKey("")
	key.Qualify("test")
	g.Expect(key.Source()).To(gomega.Equal("test"))
	g.Expect(key.Name()).To(gomega.Equal(""))

	key = FactKey("key")
	key.Qualify("test")
	g.Expect(key.Source()).To(gomega.Equal("test"))
	g.Expect(key.Name()).To(gomega.Equal("key"))

	key = FactKey("source:key")
	key.Qualify("test")
	g.Expect(key.Source()).To(gomega.Equal("test"))
	g.Expect(key.Name()).To(gomega.Equal("key"))

	key = FactKey("source:")
	key.Qualify("test")
	g.Expect(key.Source()).To(gomega.Equal("test"))
	g.Expect(key.Name()).To(gomega.Equal(""))
}

func TestEncoder(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	type Thing struct {
		Name string
		Age  int
		List []string
	}
	thing := &Thing{
		Name: "elmer",
		Age:  1,
		List: []string{"a", "b", "c", "d"},
	}

	type Test struct {
		encoder Encoder
		decoder func([]byte, any) error
	}

	cases := []Test{
		{
			encoder: &jsonEncoder{},
			decoder: func(b []byte, object any) error {
				return json.Unmarshal(b, object)
			}},
		{
			encoder: &yamlEncoder{},
			decoder: func(b []byte, object any) error {
				return yaml.Unmarshal(b, object)
			}},
	}

	for _, tc := range cases {
		en := tc.encoder
		b := &bytes.Buffer{}
		if x, cast := en.(*jsonEncoder); cast {
			x.output = b
		}
		if x, cast := en.(*yamlEncoder); cast {
			x.output = b
		}
		en.begin()
		en.embed(thing)
		en.field("field")
		en.writeStr("value")
		en.field("things")
		en.beginList()
		en.writeItem(0, 0, thing)
		en.endList()
		en.field("items")
		en.beginList()
		en.writeItem(0, 0, "item-0")
		en.writeItem(0, 1, "item-1")
		en.writeItem(0, 2, "item-2")
		en.endList()
		en.node("thing", thing)
		en.end()
		s := b.String()
		//println(s)

		err := en.error()
		g.Expect(err).To(gomega.BeNil())

		decoded := map[string]any{}
		err = tc.decoder([]byte(s), &decoded)
		g.Expect(err).To(gomega.BeNil())
	}
}

func TestEncoderError(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	for _, en := range []Encoder{&jsonEncoder{}, &yamlEncoder{}} {
		err := fmt.Errorf("")
		b := &_errorWriter{err: err}
		if x, cast := en.(*jsonEncoder); cast {
			x.output = b
		}
		if x, cast := en.(*yamlEncoder); cast {
			x.output = b
		}
		en.begin()
		en.field("root")
		en.write("value")
		en.embed(nil)
		en.end()

		g.Expect(err).To(gomega.Equal(en.error()))
	}
}

func TestManifestReader(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	b := make([]byte, 1024)

	//
	// Test marker content.

	f, err := os.CreateTemp("", "")
	if err != nil {
		t.Fatal(err)
		return
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()

	_, _ = f.WriteString(BeginMainMarker)
	_, _ = f.WriteString("\n")
	_, _ = f.WriteString("Main-ONE\n")
	_, _ = f.WriteString("Main-TWO\n")
	_, _ = f.WriteString(EndMainMarker)
	_, _ = f.WriteString("\n")

	_, _ = f.WriteString(BeginInsightsMarker)
	_, _ = f.WriteString("\r\n")
	_, _ = f.WriteString("Insight-ONE\n")
	_, _ = f.WriteString("Insight-TWO\n")
	_, _ = f.WriteString(EndInsightsMarker)
	_, _ = f.WriteString("\r\n")

	_, _ = f.WriteString(BeginDepsMarker)
	_, _ = f.WriteString("\n")
	_, _ = f.WriteString("Dep-ONE\n")
	_, _ = f.WriteString("Dep-TWO\n")
	_, _ = f.WriteString(EndDepsMarker)
	_, _ = f.WriteString("\n")
	_ = f.Close()

	r := ManifestReader{}
	err = r.Open(f.Name(), BeginMainMarker, EndMainMarker)
	g.Expect(err).To(gomega.BeNil())
	n, err := r.Read(b)
	g.Expect(err).To(gomega.BeNil())
	g.Expect(19).To(gomega.Equal(n))
	s := string(b[:n])
	g.Expect("\nMain-ONE\nMain-TWO\n").To(gomega.Equal(s))
	_ = r.Close()

	r = ManifestReader{}
	err = r.Open(f.Name(), BeginInsightsMarker, EndInsightsMarker)
	g.Expect(err).To(gomega.BeNil())
	n, err = r.Read(b)
	g.Expect(err).To(gomega.BeNil())
	g.Expect(26).To(gomega.Equal(n))
	s = string(b[:n])
	g.Expect("\r\nInsight-ONE\nInsight-TWO\n").To(gomega.Equal(s))
	_ = r.Close()

	r = ManifestReader{}
	err = r.Open(f.Name(), BeginDepsMarker, EndDepsMarker)
	g.Expect(err).To(gomega.BeNil())
	n, err = r.Read(b)
	g.Expect(err).To(gomega.BeNil())
	g.Expect(17).To(gomega.Equal(n))
	s = string(b[:n])
	g.Expect("\nDep-ONE\nDep-TWO\n").To(gomega.Equal(s))
	_ = r.Close()

	//
	// Test marker not found.

	r = ManifestReader{}
	err = r.Open(f.Name(), "XX", EndInsightsMarker)
	g.Expect(err).ToNot(gomega.BeNil())
	err = r.Open(f.Name(), BeginInsightsMarker, "XX")
	g.Expect(err).ToNot(gomega.BeNil())
	err = r.Open(f.Name(), EndDepsMarker, BeginDepsMarker)
	g.Expect(err).ToNot(gomega.BeNil())

	//
	// Test empty marker sections.

	f2, err := os.CreateTemp("", "")
	if err != nil {
		t.Fatal(err)
		return
	}
	defer func() {
		_ = f2.Close()
		_ = os.Remove(f2.Name())
	}()
	_, _ = f2.WriteString(BeginMainMarker)
	_, _ = f2.WriteString("\n")
	_, _ = f2.WriteString(EndMainMarker)
	_, _ = f2.WriteString("\n")
	_ = f2.Close()
	r = ManifestReader{}
	err = r.Open(f2.Name(), BeginMainMarker, EndMainMarker)
	g.Expect(err).To(gomega.BeNil())
	n, err = r.Read(b)
	g.Expect(err).To(gomega.BeNil())
	g.Expect(1).To(gomega.Equal(n))
}

type _errorWriter struct {
	err error
}

func (f *_errorWriter) Write(p []byte) (int, error) {
	return 0, f.err
}

func TestAuthenticateMiddleware(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	// Test that Authenticate returns a middleware function
	middleware := Authenticate()
	g.Expect(middleware).ToNot(gomega.BeNil())

	// Test early abort - Authenticate should bail if context is already aborted
	// and not modify the abort state
	ctx := &gin.Context{
		Request: &http.Request{
			Header: http.Header{},
			Method: http.MethodGet,
		},
	}
	ctx.Abort()

	middleware(ctx)

	// Should still be aborted, but not have progressed further
	g.Expect(ctx.IsAborted()).To(gomega.BeTrue())
}

func TestRequiredMiddleware(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scope := "test.scope"

	// Test that Required returns a middleware function
	middleware := Required(scope)
	g.Expect(middleware).ToNot(gomega.BeNil())

	// Test early abort - Required should bail if context is already aborted
	// and not modify the abort state
	ctx := &gin.Context{
		Request: &http.Request{
			Header: http.Header{},
			Method: http.MethodGet,
		},
	}
	ctx.Abort()

	middleware(ctx)

	// Should still be aborted
	g.Expect(ctx.IsAborted()).To(gomega.BeTrue())
}

// keyContext returns a context with a JSON body and the key path parameter.
func keyContext(method, key, body string) (ctx *gin.Context) {
	gin.SetMode(gin.TestMode)
	ctx, _ = gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Params = gin.Params{
		{Key: "id", Value: "1"},
		{Key: Key, Value: key},
	}
	return
}

// keyRejected returns true when the handler reported a bad request.
func keyRejected(ctx *gin.Context) (rejected bool) {
	for _, err := range ctx.Errors {
		if errors.Is(err.Err, &BadRequestError{}) {
			rejected = true
		}
	}
	return
}

func TestValidKey(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	h := BaseHandler{}
	for _, key := range []string{
		"",
		"foobar",
		"ui.target.order",
		"git.insecure.enabled",
		"my-key_1~x",
		"a:b",
	} {
		g.Expect(h.validKey("Setting key", key)).To(gomega.BeNil(), key)
	}
	for _, key := range []string{
		"foo bar",
		"foo/bar",
		"foo?bar",
		"foo#bar",
		"foo%bar",
		"café",
		"tab\there",
	} {
		err := h.validKey("Setting key", key)
		g.Expect(err).ToNot(gomega.BeNil(), key)
		g.Expect(errors.Is(err, &BadRequestError{})).To(gomega.BeTrue(), key)
	}
}

func TestSettingCreateKey(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	h := SettingHandler{}
	ctx := keyContext(http.MethodPost, "", `{"key":"foo bar","value":1}`)
	h.Create(ctx)
	g.Expect(keyRejected(ctx)).To(gomega.BeTrue())
	ctx = keyContext(http.MethodPost, "foo/bar", `1`)
	h.CreateByKey(ctx)
	g.Expect(keyRejected(ctx)).To(gomega.BeTrue())
}

func TestFactKeys(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	h := ApplicationHandler{}
	// Created with a key that needs encoding.
	ctx := keyContext(http.MethodPost, "", `{"key":"a b","source":"analysis","value":1}`)
	h.FactCreate(ctx)
	g.Expect(keyRejected(ctx)).To(gomega.BeTrue())
	// Created with a source that needs encoding.
	ctx = keyContext(http.MethodPost, "", `{"key":"ab","source":"a/b","value":1}`)
	h.FactCreate(ctx)
	g.Expect(keyRejected(ctx)).To(gomega.BeTrue())
	// Put by key.
	ctx = keyContext(http.MethodPut, "analysis:a b", `1`)
	h.FactPut(ctx)
	g.Expect(keyRejected(ctx)).To(gomega.BeTrue())
	// Replace a source with a name that needs encoding.
	ctx = keyContext(http.MethodPut, "analysis:", `{"a b":1}`)
	h.FactReplace(ctx, FactKey("analysis:"))
	g.Expect(keyRejected(ctx)).To(gomega.BeTrue())
}

func TestValidateDocument(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	namespace := Settings.Namespace
	t.Cleanup(func() {
		Settings.Namespace = namespace
	})
	Settings.Namespace = "konveyor-tackle"
	type Resource struct {
		Coordinates *api.Document
	}
	h := BaseHandler{}
	ctx := &gin.Context{}
	RichContext(ctx).Client = simulator.New()
	// valid.
	err := h.Validate(ctx, &Resource{
		Coordinates: &api.Document{
			Schema: "cloudfoundry-coordinates",
			Content: api.Map{
				"organization": "org",
				"space":        "space",
				"name":         "app",
			},
		},
	})
	g.Expect(err).To(gomega.BeNil())
	// schema violation.
	err = h.Validate(ctx, &Resource{
		Coordinates: &api.Document{
			Schema:  "cloudfoundry-coordinates",
			Content: api.Map{"name": "app"},
		},
	})
	g.Expect(errors.Is(err, &BadRequestError{})).To(gomega.BeTrue())
	// unknown schema.
	err = h.Validate(ctx, &Resource{
		Coordinates: &api.Document{
			Schema:  "unknown",
			Content: api.Map{},
		},
	})
	g.Expect(errors.Is(err, &BadRequestError{})).To(gomega.BeTrue())
	g.Expect(errors.Is(err, &jsd.NotFound{})).To(gomega.BeFalse())
	// schema inventory cannot be listed.
	RichContext(ctx).Client = &schemaListFailed{Client: simulator.New()}
	err = h.Validate(ctx, &Resource{
		Coordinates: &api.Document{
			Schema: "cloudfoundry-coordinates",
			Content: api.Map{
				"organization": "org",
				"space":        "space",
				"name":         "app",
			},
		},
	})
	g.Expect(err).ToNot(gomega.BeNil())
	g.Expect(errors.Is(err, &BadRequestError{})).To(gomega.BeFalse())
	g.Expect(errors.Is(err, errSchemaList)).To(gomega.BeTrue())
}

var errSchemaList = errors.New("schema list failed")

// schemaListFailed is a client that cannot list resources.
type schemaListFailed struct {
	*simulator.Client
}

func (c *schemaListFailed) List(context.Context, client.ObjectList, ...client.ListOption) (err error) {
	err = errSchemaList
	return
}
