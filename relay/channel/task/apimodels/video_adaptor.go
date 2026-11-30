package apimodels

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

const VideoPlatform = "apimodels-video"

// MatchesVideo matches any non-empty model routed through the APIMODELS channel base URL.
func MatchesVideo(base, modelName string) bool {
	u, err := url.Parse(base)
	return err == nil &&
		u.Scheme == "https" &&
		strings.EqualFold(u.Host, "api.apimodels.app") &&
		u.User == nil &&
		strings.TrimSpace(modelName) != ""
}

type VideoAdaptor struct{ taskcommon.BaseBilling }

func (*VideoAdaptor) Init(*relaycommon.RelayInfo) {}

func (*VideoAdaptor) ValidateRequestAndSetAction(c *gin.Context, info *relaycommon.RelayInfo) *taskdto.TaskError {
	if !MatchesVideo(info.ChannelBaseUrl, info.OriginModelName) {
		return service.TaskErrorWrapperLocal(fmt.Errorf("selected channel is not APIMODELS"), "invalid_channel", http.StatusBadRequest)
	}
	if _, err := videoRequestBody(c, info); err != nil {
		return service.TaskErrorWrapperLocal(err, "invalid_video_request", http.StatusBadRequest)
	}
	if info.TaskRelayInfo == nil {
		info.TaskRelayInfo = &relaycommon.TaskRelayInfo{}
	}
	info.Action = "video"
	return nil
}

func (*VideoAdaptor) EstimateBilling(_ *gin.Context, _ *relaycommon.RelayInfo) map[string]float64 {
	return nil
}

func (*VideoAdaptor) BuildRequestURL(info *relaycommon.RelayInfo) (string, error) {
	u, err := url.Parse(info.ChannelBaseUrl)
	if err != nil {
		return "", err
	}
	u.Path = "/v1/video/generations"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func (*VideoAdaptor) BuildRequestHeader(_ *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	req.Header.Set("Authorization", "Bearer "+info.ApiKey)
	req.Header.Set("Content-Type", "application/json")
	return nil
}

func (*VideoAdaptor) BuildRequestBody(c *gin.Context, info *relaycommon.RelayInfo) (io.Reader, error) {
	body, err := videoRequestBody(c, info)
	if err != nil {
		return nil, err
	}
	b, err := common.Marshal(body)
	return bytes.NewReader(b), err
}

func videoRequestBody(c *gin.Context, info *relaycommon.RelayInfo) (map[string]any, error) {
	var body map[string]any
	if err := common.UnmarshalBodyReusableNoCopy(c, &body); err != nil {
		return nil, err
	}
	if body == nil {
		return nil, fmt.Errorf("JSON object required")
	}
	if extractNonEmptyString(body, "prompt") == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	if _, hasDuration := body["duration"]; !hasDuration {
		if secVal, hasSeconds := body["seconds"]; hasSeconds {
			switch v := secVal.(type) {
			case float64:
				body["duration"] = int(v)
			case int:
				body["duration"] = v
			case string:
				if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && parsed > 0 {
					body["duration"] = parsed
				}
			}
		}
	}
	body["model"] = info.OriginModelName
	return body, nil
}

func (a *VideoAdaptor) DoRequest(c *gin.Context, info *relaycommon.RelayInfo, body io.Reader) (*http.Response, error) {
	return channel.DoTaskApiRequest(a, c, info, body)
}

func (*VideoAdaptor) ParseResponse(_ *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*channel.TaskSubmitResponse, *taskdto.TaskError) {
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, service.TaskErrorWrapperLocal(err, "invalid_response", http.StatusBadGateway)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, service.TaskErrorWrapperLocal(
			fmt.Errorf("APIMODELS HTTP %d: %s", resp.StatusCode, truncateSnippet(b, 240)),
			"upstream_error",
			resp.StatusCode,
		)
	}
	var raw map[string]any
	if err = common.Unmarshal(b, &raw); err != nil || raw == nil {
		return nil, service.TaskErrorWrapperLocal(
			fmt.Errorf("invalid APIMODELS video task response (status=%d): %s", resp.StatusCode, truncateSnippet(b, 240)),
			"invalid_response",
			http.StatusBadGateway,
		)
	}
	if codeVal, hasCode := raw["code"]; hasCode {
		if codeNum, ok := codeVal.(float64); ok && int(codeNum) != 200 && int(codeNum) != 0 {
			msg := extractNonEmptyString(raw, "msg", "message", "error")
			if msg == "" {
				msg = truncateSnippet(b, 240)
			}
			return nil, service.TaskErrorWrapperLocal(
				fmt.Errorf("APIMODELS error code %d: %s", int(codeNum), msg),
				"upstream_error",
				http.StatusBadGateway,
			)
		}
	}

	taskID := ""
	var dataMap map[string]any
	if dm, ok := raw["data"].(map[string]any); ok {
		dataMap = dm
		taskID = extractNonEmptyString(dm, "taskId", "task_id", "id")
	}
	if taskID == "" {
		taskID = extractNonEmptyString(raw, "taskId", "task_id", "id")
	}
	if taskID != "" {
		publicID := taskID
		if info != nil && info.TaskRelayInfo != nil && info.PublicTaskID != "" {
			publicID = info.PublicTaskID
		}
		return &channel.TaskSubmitResponse{
			UpstreamTaskID: taskID,
			TaskData:       b,
			ClientResponse: map[string]any{
				"code":    200,
				"task_id": publicID,
				"data": map[string]any{
					"taskId":  publicID,
					"task_id": publicID,
				},
			},
		}, nil
	}

	videoURL := ""
	if dataMap != nil {
		for _, k := range []string{"resultUrls", "result_urls", "video_url", "videoUrl", "urls", "url"} {
			if videoURL = extractFirstURL(dataMap[k]); videoURL != "" {
				break
			}
		}
	}
	if videoURL == "" {
		for _, k := range []string{"resultUrls", "result_urls", "video_url", "videoUrl", "urls", "url"} {
			if videoURL = extractFirstURL(raw[k]); videoURL != "" {
				break
			}
		}
	}
	if videoURL != "" {
		immediateID := ""
		if info != nil && info.TaskRelayInfo != nil {
			immediateID = info.PublicTaskID
		}
		if immediateID == "" {
			immediateID = "apimodels-video-sync"
		}
		return &channel.TaskSubmitResponse{
			UpstreamTaskID: immediateID,
			TaskData:       b,
			ClientResponse: raw,
			Immediate: &relaycommon.TaskInfo{
				Status:   string(model.TaskStatusSuccess),
				Progress: taskcommon.ProgressComplete,
				Url:      videoURL,
			},
		}, nil
	}

	return nil, service.TaskErrorWrapperLocal(
		fmt.Errorf("invalid APIMODELS video task response (status=%d): %s", resp.StatusCode, truncateSnippet(b, 240)),
		"invalid_response",
		http.StatusBadGateway,
	)
}

func (*VideoAdaptor) GetModelList() []string { return nil }
func (*VideoAdaptor) GetChannelName() string { return VideoPlatform }

func (*VideoAdaptor) FetchTask(base, key string, task *model.Task, proxy string) (*http.Response, error) {
	if !MatchesVideo(base, task.Properties.OriginModelName) || key == "" || task.PrivateData.Key == "" || key != task.PrivateData.Key {
		return nil, fmt.Errorf("invalid APIMODELS video polling channel or credential")
	}
	endpoint, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	endpoint.Path = "/v1/video/generations"
	endpoint.RawQuery = url.Values{"task_id": {task.GetUpstreamTaskID()}}.Encode()
	endpoint.Fragment = ""
	req, err := http.NewRequest(http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client, err := service.GetHttpClientWithProxy(proxy)
	if err != nil {
		return nil, err
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return noRedirects.Do(req)
}

func (*VideoAdaptor) ParseTaskResult(_ *model.Task, _ *http.Response, body []byte) (*relaycommon.TaskInfo, error) {
	var raw map[string]any
	if err := common.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, fmt.Errorf("invalid APIMODELS video response: %s", truncateSnippet(body, 200))
	}
	if codeVal, hasCode := raw["code"]; hasCode {
		if codeNum, ok := codeVal.(float64); ok && int(codeNum) != 200 && int(codeNum) != 0 {
			return nil, fmt.Errorf("invalid APIMODELS video response (code=%d)", int(codeNum))
		}
	}
	dataMap, _ := raw["data"].(map[string]any)
	if dataMap == nil {
		dataMap = raw
	}
	state := strings.ToLower(extractNonEmptyString(dataMap, "state", "status"))
	failMsg := extractNonEmptyString(dataMap, "failMsg", "fail_msg", "error", "message")
	videoURL := ""
	for _, k := range []string{"resultUrls", "result_urls", "video_url", "videoUrl", "urls", "url"} {
		if videoURL = extractFirstURL(dataMap[k]); videoURL != "" {
			break
		}
	}
	result := &relaycommon.TaskInfo{}
	switch state {
	case "completed", "succeeded", "success", "done":
		result.Status = string(model.TaskStatusSuccess)
		result.Url = videoURL
	case "failed", "error", "canceled", "cancelled":
		result.Status = string(model.TaskStatusFailure)
		result.Reason = failMsg
	case "pending", "queued", "submitted":
		result.Status = string(model.TaskStatusQueued)
	case "processing", "running", "in_progress":
		result.Status = string(model.TaskStatusInProgress)
	default:
		if videoURL != "" {
			result.Status = string(model.TaskStatusSuccess)
			result.Url = videoURL
			return result, nil
		}
		return nil, fmt.Errorf("unknown APIMODELS video task state: %q", state)
	}
	return result, nil
}
