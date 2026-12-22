package admin

import (
	"context"
	"strconv"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// 删除保留原有无请求体接口。缺省和显式版本 0 的含义不同。
func membershipDeleteContext(c *gin.Context, id int64) (context.Context, bool) {
	ctx := c.Request.Context()
	values, present := c.GetQueryArray("membership_version")
	if !present {
		return ctx, true
	}
	if len(values) == 1 {
		version, err := strconv.ParseInt(values[0], 10, 64)
		if err == nil && version >= 0 {
			return service.WithMembershipVersions(ctx, map[int64]int64{id: version}), true
		}
	}
	response.BadRequest(c, "分组关系版本无效")
	return nil, false
}

// 逐项结果只公开可供界面区分的两种冲突，不泄露底层失败信息。
func membershipConflictReason(err error) string {
	switch reason := infraerrors.Reason(err); reason {
	case "MEMBERSHIP_MANAGED", "MEMBERSHIP_VERSION_CONFLICT":
		return reason
	default:
		return ""
	}
}
