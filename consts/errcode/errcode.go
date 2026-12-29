package errcode

import (
	"errors"
	"net/http"
)

// 业务错误码定义（按模块分段，统一在此管理）。
const (
	CodeOK                 = 0
	CodeInvalidParam       = 100400
	CodeUnauthorized       = 100401
	CodeForbidden          = 100403
	CodeNotFound           = 100404
	CodeConflict           = 100409
	CodePayloadTooLarge    = 100413
	CodeTooManyRequests    = 100429
	CodeInternal           = 100500
	CodeBadGateway         = 100502
	CodeServiceUnavailable = 100503
	CodeGatewayTimeout     = 100504
)

// Error 表示携带业务错误码、对应 HTTP 状态码与可选结构化详情的领域错误。
type Error struct {
	Code       int
	HTTPStatus int
	Message    string
	Data       any
	Err        error
}

// Error 实现 error 接口。
func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

// Unwrap 支持 errors.Is 与 errors.As 解包底层原因。
func (e *Error) Unwrap() error { return e.Err }

// New 构造不带底层包装的业务错误。
func New(code, httpStatus int, msg string) *Error {
	return &Error{Code: code, HTTPStatus: httpStatus, Message: msg}
}

// Wrap 构造包装底层错误的业务错误。
func Wrap(code, httpStatus int, msg string, err error) *Error {
	return &Error{Code: code, HTTPStatus: httpStatus, Message: msg, Err: err}
}

// InvalidParam 返回参数校验失败错误。
func InvalidParam(msg string) *Error {
	return New(CodeInvalidParam, http.StatusBadRequest, msg)
}

// Unauthorized 返回鉴权失败错误。
func Unauthorized(msg string) *Error {
	return New(CodeUnauthorized, http.StatusUnauthorized, msg)
}

// Forbidden 返回无权限访问错误（HTTP 403）。
func Forbidden(msg string) *Error {
	return New(CodeForbidden, http.StatusForbidden, msg)
}

// TooManyRequests 返回触发限流错误（HTTP 429）。
func TooManyRequests(msg string) *Error {
	return New(CodeTooManyRequests, http.StatusTooManyRequests, msg)
}

// NotFound 返回资源不存在错误。
func NotFound(msg string) *Error {
	return New(CodeNotFound, http.StatusNotFound, msg)
}

// Conflict 返回资源冲突错误。
func Conflict(msg string) *Error {
	return New(CodeConflict, http.StatusConflict, msg)
}

// ConflictWithData 返回附带结构化冲突详情（如 merge_conflict / blocking_files）的 409 错误。
func ConflictWithData(msg string, data any) *Error {
	return &Error{Code: CodeConflict, HTTPStatus: http.StatusConflict, Message: msg, Data: data}
}

// PayloadTooLarge 返回请求体或产物大小超出上限错误（HTTP 413）。
func PayloadTooLarge(msg string) *Error {
	return New(CodePayloadTooLarge, http.StatusRequestEntityTooLarge, msg)
}

// PayloadTooLargeWithData 返回附带摘要数据（如超限 diff_stat）的 413 错误。
func PayloadTooLargeWithData(msg string, data any) *Error {
	return &Error{Code: CodePayloadTooLarge, HTTPStatus: http.StatusRequestEntityTooLarge, Message: msg, Data: data}
}

// BadGateway 返回上游执行或远端 Git 推送失败错误（HTTP 502）。
func BadGateway(msg string, err error) *Error {
	return Wrap(CodeBadGateway, http.StatusBadGateway, msg, err)
}

// ServiceUnavailable 返回服务未就绪或上游不可用错误。
func ServiceUnavailable(msg string, err error) *Error {
	return Wrap(CodeServiceUnavailable, http.StatusServiceUnavailable, msg, err)
}

// GatewayTimeout 返回上游调用超时错误。
func GatewayTimeout(msg string, err error) *Error {
	return Wrap(CodeGatewayTimeout, http.StatusGatewayTimeout, msg, err)
}

// FromError 从任意 error 提取业务错误；非业务错误统一映射为 500 内部错误。
func FromError(err error) *Error {
	if err == nil {
		return nil
	}
	var bizErr *Error
	if errors.As(err, &bizErr) {
		return bizErr
	}
	return Wrap(CodeInternal, http.StatusInternalServerError, "internal server error", err)
}
