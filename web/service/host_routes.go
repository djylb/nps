package service

import (
	"github.com/djylb/nps/lib/file"
	"github.com/djylb/nps/lib/model"
)

// HostRoutes is the route order of the stored host entries, as the data
// plane selects routes (lib/file and model.SelectHost).
type HostRoutes interface {
	RouteViews(hosts []*model.Host) map[int]file.RouteView
	MatchHost(host, scheme, path string, explain bool) model.HostSelection
	SiteTable(name string) (model.HostSelection, map[int][]model.RouteWarning)
	MoveRegex(id int, up bool) error
	PreviewHost(draft *model.Host, samples []string) file.HostPreview
	ExcludeFromSubtree(id int, host string, exclude bool) error
}
