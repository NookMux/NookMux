package vendormetacontroller_test

import (
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	vendormetacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/vendor_meta"
	"github.com/NookMux/NookMux/internal/i18n"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
)

// vendorPageData 是供应商列表接口 data 里与读取有关的字段。
type vendorPageData struct {
	Items []vendormetastore.Vendor `json:"items"`
	Total int                      `json:"total"`
}

// assertVendorListStopsOnCountFailure 供应商总数统计失败时，列表接口返回数据库错误，
// 不以 total 为 0 的分页数据返回成功。
func assertVendorListStopsOnCountFailure(t *testing.T) {
	t.Helper()

	testsupport.SeedVendor(t, "vendor-a")
	testsupport.SeedVendor(t, "vendor-b")
	list := testsupport.Request{Method: http.MethodGet, Target: "/api/vendors/"}

	// 对照：列表带准确的总数。
	healthy := testsupport.Call(t, vendormetacontroller.GetAllVendors, list)
	testsupport.AssertAPISuccess(t, healthy)
	var data vendorPageData
	testsupport.DecodeData(t, healthy, &data)
	if data.Total != 2 || len(data.Items) != 2 {
		t.Errorf("列表 total = %d、条数 = %d, want 2、2", data.Total, len(data.Items))
	}

	// 总数是对 vendors 表的 count(*) 读取。
	stop := testsupport.FailReads(t, testsupport.CountOf("vendors"))
	testsupport.AssertAPIFailure(t, testsupport.Call(t, vendormetacontroller.GetAllVendors, list), i18n.MsgDatabaseError)
	stop()
}

func TestVendorListStopsOnCountFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &vendormetastore.Vendor{})
	assertVendorListStopsOnCountFailure(t)
}
