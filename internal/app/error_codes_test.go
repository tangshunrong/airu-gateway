package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIErrorCodes(t *testing.T) {
	cases := []struct {
		status int
		msg    string
		want   string
	}{
		{400, "模型名称无效", "validation_error"},
		{400, "bad input", "bad_request"},
		{401, "需要管理员登录（请先登录）", "unauthorized"},
		{403, "需要配置写权限（config:write）", "forbidden"},
		{404, "用户不存在", "not_found"},
		{409, "团队名称重复：a", "conflict"},
		{429, "too many", "rate_limited"},
		{503, "缓存未初始化", "not_enabled"},
		{504, "timeout", "gateway_timeout"},
		{500, "unexpected", "internal_error"},
	}
	for _, tc := range cases {
		if got := apiErrorCode(tc.status, tc.msg); got != tc.want {
			t.Errorf("apiErrorCode(%d, %q) = %q, want %q", tc.status, tc.msg, got, tc.want)
		}
	}
	rec := httptest.NewRecorder()
	sendAPIError(rec, http.StatusBadRequest, "配置无效")
	if !strings.Contains(rec.Body.String(), `"code":"validation_error"`) {
		t.Fatalf("sendAPIError missing machine code: %s", rec.Body.String())
	}
}
