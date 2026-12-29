package common

// HeaderRequestID 是透传链路追踪标识的标准 HTTP 头。
const HeaderRequestID = "X-Request-ID"

// Response 定义统一的 HTTP JSON 响应结构。
type Response struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      any    `json:"data,omitempty"`
}

// OK 构造成功响应体。
func OK(requestID string, data any) Response {
	return Response{
		Code:      0,
		Message:   "ok",
		RequestID: requestID,
		Data:      data,
	}
}

// Fail 构造错误响应体。
func Fail(requestID string, code int, message string) Response {
	return Response{
		Code:      code,
		Message:   message,
		RequestID: requestID,
	}
}

// FailWithData 构造附带结构化错误详情（如 merge_conflict / diff_stat）的错误响应体。
func FailWithData(requestID string, code int, message string, data any) Response {
	return Response{
		Code:      code,
		Message:   message,
		RequestID: requestID,
		Data:      data,
	}
}
