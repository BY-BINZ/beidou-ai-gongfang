package apimodels

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVideoModelsRouteAndSubmit(t *testing.T) {
	assert.False(t, MatchesVideo("https://api.apimodels.app", ""))
	assert.False(t, MatchesVideo("https://other.example", "muse-video"))
	for _, name := range []string{"muse-video", "seedance-2-mini", "seedance-2.5"} {
		t.Run(name, func(t *testing.T) {
			require.True(t, MatchesVideo("https://api.apimodels.app", name))
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/v1/video/generations", r.URL.Path)
				var body map[string]any
				b, e := io.ReadAll(r.Body)
				require.NoError(t, e)
				require.NoError(t, common.Unmarshal(b, &body))
				assert.Equal(t, name, body["model"])
				assert.Equal(t, "cat walking in rain", body["prompt"])
				assert.Equal(t, float64(5), body["duration"])
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":200,"data":{"taskId":"upstream-vid-1"}}`))
			}))
			defer upstream.Close()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/video/generations", strings.NewReader(`{"model":"`+name+`","prompt":"cat walking in rain","seconds":"5","aspect_ratio":"9:16"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			info := &relaycommon.RelayInfo{
				OriginModelName: name,
				ChannelMeta:     &relaycommon.ChannelMeta{ChannelBaseUrl: upstream.URL, ApiKey: "key"},
				TaskRelayInfo:   &relaycommon.TaskRelayInfo{},
			}
			a := &VideoAdaptor{}
			body, e := a.BuildRequestBody(c, info)
			require.NoError(t, e)
			resp, e := a.DoRequest(c, info, body)
			require.NoError(t, e)
			defer resp.Body.Close()
			parsed, taskErr := a.ParseResponse(c, resp, info)
			require.Nil(t, taskErr)
			assert.Equal(t, "upstream-vid-1", parsed.UpstreamTaskID)
		})
	}
}

func TestVideoPollRejectsUntrustedBaseAndRedirect(t *testing.T) {
	task := &model.Task{
		Properties:  model.Properties{OriginModelName: "muse-video"},
		PrivateData: model.TaskPrivateData{Key: "saved", UpstreamTaskID: "vid-123"},
	}
	adaptor := &VideoAdaptor{}
	_, err := adaptor.FetchTask("https://other.example", "saved", task, "")
	require.Error(t, err)
	_, err = adaptor.FetchTask("https://api.apimodels.app", "wrong", task, "")
	require.Error(t, err)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect must not be followed")
	}))
	defer server.Close()

	previous := http.DefaultClient.Transport
	http.DefaultClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, "https://api.apimodels.app/v1/video/generations?task_id=vid-123", r.URL.String())
		assert.Equal(t, "Bearer saved", r.Header.Get("Authorization"))
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {server.URL}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})
	t.Cleanup(func() { http.DefaultClient.Transport = previous })

	resp, err := adaptor.FetchTask("https://api.apimodels.app", "saved", task, "")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusFound, resp.StatusCode)
}

func TestVideoParseTaskResult(t *testing.T) {
	adaptor := &VideoAdaptor{}
	okInfo, err := adaptor.ParseTaskResult(&model.Task{}, nil, []byte(`{"code":200,"data":{"taskId":"t1","state":"completed","resultUrls":["https://cdn.example/out.mp4"]}}`))
	require.NoError(t, err)
	assert.Equal(t, string(model.TaskStatusSuccess), okInfo.Status)
	assert.Equal(t, "https://cdn.example/out.mp4", okInfo.Url)

	failInfo, err := adaptor.ParseTaskResult(&model.Task{}, nil, []byte(`{"code":200,"data":{"taskId":"t2","state":"failed","failMsg":"moderation rejected"}}`))
	require.NoError(t, err)
	assert.Equal(t, string(model.TaskStatusFailure), failInfo.Status)
	assert.Equal(t, "moderation rejected", failInfo.Reason)
}
