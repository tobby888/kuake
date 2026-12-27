package tui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/kuake/quarkdav/pkg/quark"
)

func TestLoginReasonShowsSpecificStage(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&quark.LoginError{Stage: quark.LoginStageToken, Err: fmt.Errorf("decode failed")}, "获取登录二维码失败"},
		{&quark.LoginError{Stage: quark.LoginStagePoll, Err: fmt.Errorf("timeout")}, "查询扫码状态失败"},
		{&quark.LoginError{Stage: quark.LoginStageStatus, Status: 55401, Message: "Login Status Not Found"}, "状态 55401"},
		{&quark.LoginError{Stage: quark.LoginStageExchange, Err: fmt.Errorf("dial failed")}, "换取登录凭据时网络请求失败"},
		{&quark.LoginError{Stage: quark.LoginStageAccount}, "未返回账号资料"},
		{&quark.LoginError{Stage: quark.LoginStageValidation, Err: fmt.Errorf("drive validation returned no data")}, "未通过网盘校验"},
		{&quark.LoginError{Stage: quark.LoginStageCookie}, "没有下发登录 Cookie"},
		{&quark.LoginError{Stage: quark.LoginStageCookie, Message: "native code=0; cookies=ctoken@pan.quark.cn"}, "native code=0"},
		{&quark.LoginError{Stage: quark.LoginStageOfficialBridge, Err: fmt.Errorf("timed out waiting for official renderer target")}, "timed out waiting for official renderer target"},
		{&quark.LoginError{Stage: quark.LoginStageOfficialBridge, Err: fmt.Errorf("official native bridge did not start: this quarkdav.exe is running from a restricted directory; copy quarkdav.exe to %%TEMP%% and run that copy: timed out waiting for official client debugging endpoint")}, "复制到 %TEMP%"},
		{&quark.LoginError{Stage: quark.LoginStageValidation, Err: &quark.APIError{HTTPStatus: http.StatusUnauthorized, Code: 31001}}, "HTTP 401 / 31001"},
		{&quark.LoginError{Stage: quark.LoginStageNativeValidation, Err: &quark.APIError{HTTPStatus: http.StatusUnauthorized, Code: 31001}}, "官方客户端已确认并下发 Cookie"},
		{&quark.LoginError{Stage: quark.LoginStageNativeValidation, Err: fmt.Errorf("native login validation failed: %w", &quark.SessionValidationError{HTTPStatus: 200, Status: 200, Code: 0, Message: "OK", DataShape: "absent"})}, "data=absent"},
	}
	for _, tc := range cases {
		got := reason(tc.err)
		if !strings.Contains(got, tc.want) || got == "操作失败，请检查网络、会话和本地磁盘空间后重试" {
			t.Errorf("reason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
