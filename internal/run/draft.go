package run

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/object"
)

// ErrNoPublish: the agent of the object has no transition that publishes a package.
var ErrNoPublish = errors.New("the object publishes no package")

// Draft is the package an object would publish now.
type Draft struct {
	Files []PublishFile
	// Creator is the account that created the object; uuid.Nil before accounts and from chats.
	Creator uuid.UUID
}

// DraftPackage renders the parameters of the @publish transition of the object on the object as it is
// now: the files a publication would take, whatever agent the package of the object is. The caller
// decides who may see them.
func (e *Engine) DraftPackage(ctx context.Context, id string) (Draft, error) {
	o, err := e.loadObject(ctx, e.pool, id, false)
	if err != nil {
		return Draft{}, err
	}
	files, err := draftFiles(o)
	if err != nil {
		return Draft{}, err
	}
	w, err := e.workOf(ctx, e.pool, o.ID)
	if err != nil {
		return Draft{}, err
	}
	if files, err = w.whole(files); err != nil {
		return Draft{}, err
	}
	return Draft{Files: files, Creator: o.CreatedAccount}, nil
}

// draftFiles renders the parameters of the @publish transition of the object on its state: the files a
// publication would take. ErrNoPublish – the object publishes nothing.
func draftFiles(o objectRow) ([]PublishFile, error) {
	for _, tr := range o.Spec.Transitions {
		if tr.Action != ActionPublish {
			continue
		}
		params, err := object.Params(TransitionPrefix+tr.To, tr.Params, object.ParamsData{ID: o.ID.String(), Key: o.Key, Title: o.Title,
			Rev: o.Rev, Attrs: o.Attrs, State: o.State, From: o.Stage, To: tr.To})
		if err != nil {
			return nil, &PublishError{Code: "invalid", Msg: "transition parameters: " + err.Error()}
		}
		return publishFiles(params)
	}
	return nil, ErrNoPublish
}
