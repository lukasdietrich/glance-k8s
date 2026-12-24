package extension

import (
	"encoding"
	"net/http"

	"github.com/labstack/echo/v5"
	"go.yaml.in/yaml/v3"

	"github.com/lukasdietrich/glance-k8s/internal/k8s"
)

func nodes(cluster *k8s.Cluster) echo.HandlerFunc {
	type Data struct {
		Nodes k8s.NodeSlice
	}

	return func(ctx *echo.Context) error {
		nodes, err := cluster.Nodes(ctx.Request().Context())
		if err != nil {
			return err
		}

		data := Data{
			Nodes: nodes,
		}

		return ctx.Render(http.StatusOK, "widgets/nodes", data)
	}
}

var (
	_ encoding.TextUnmarshaler = &appsDefaults{}
)

type appsDefaults struct {
	SameTab bool `yaml:"same-tab"`
}

func (a *appsDefaults) UnmarshalText(text []byte) error {
	return yaml.Unmarshal(text, a)
}

func apps(cluster *k8s.Cluster) echo.HandlerFunc {
	type Request struct {
		ShowIf   []string     `query:"show-if"`
		Defaults appsDefaults `query:"defaults"`
	}

	type Data struct {
		Apps     k8s.AppSlice
		Defaults appsDefaults
	}

	return func(ctx *echo.Context) error {
		req := Request{
			ShowIf: nil,
			Defaults: appsDefaults{
				SameTab: false,
			},
		}

		if err := ctx.Bind(&req); err != nil {
			return err
		}

		opts := k8s.AppsOptions{
			ShowIf: req.ShowIf,
		}

		apps, err := cluster.Apps(ctx.Request().Context(), opts)
		if err != nil {
			return err
		}

		data := Data{
			Apps:     apps,
			Defaults: req.Defaults,
		}

		return ctx.Render(http.StatusOK, "widgets/apps", data)
	}
}
