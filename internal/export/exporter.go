package export

import (
	"context"
	"errors"
	"fmt"
	"io"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// exporter is app.Exporter.
type exporter struct{ app *app.App }

func (x exporter) Export(ctx context.Context, r model.ExportRequest, create func(name string) (io.WriteCloser, error)) (res model.ExportResult, err error) {
	in := request{tenant: r.Tenant, format: formatZIP, byYear: r.ByYear, volumeSize: r.VolumeSize}
	if r.Year != 0 {
		in.year = fmt.Sprintf("%04d", r.Year)
	}
	ctx = tenancy.With(ctx, tenancy.TenantActor(r.Tenant))
	p, err := newPlan(ctx, x.app, in)
	if err != nil {
		return res, err
	}
	defer p.close()
	for _, v := range p.volumes {
		w, err := create(p.filename(v))
		if err != nil {
			return res, err
		}
		if err := errors.Join(p.write(ctx, v, w), w.Close()); err != nil {
			return res, err
		}
	}
	return model.ExportResult{Documents: p.documents, Volumes: len(p.volumes), Damaged: len(p.damaged)}, nil
}
