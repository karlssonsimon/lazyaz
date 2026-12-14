package app

import (
	"github.com/karlssonsimon/lazyaz/internal/acapp"
	"testing"

	"github.com/karlssonsimon/lazyaz/internal/blobapp"
	"github.com/karlssonsimon/lazyaz/internal/dashapp"
	"github.com/karlssonsimon/lazyaz/internal/kvapp"
	"github.com/karlssonsimon/lazyaz/internal/sbapp"
)

func TestChildModelsImplementParentCapabilities(t *testing.T) {
	var _ subscriptionTab = blobapp.Model{}
	var _ themedTab = blobapp.Model{}
	var _ navigationTab = blobapp.Model{}

	var _ subscriptionTab = sbapp.Model{}
	var _ themedTab = sbapp.Model{}
	var _ navigationTab = sbapp.Model{}

	var _ subscriptionTab = kvapp.Model{}
	var _ themedTab = kvapp.Model{}
	var _ navigationTab = kvapp.Model{}

	var _ subscriptionTab = acapp.Model{}
	var _ themedTab = acapp.Model{}
	var _ navigationTab = acapp.Model{}
	var _ credentialTab = acapp.Model{}
	var _ textInputTab = acapp.Model{}
	var _ helpTab = acapp.Model{}

	var _ subscriptionTab = dashapp.Model{}
	var _ themedTab = dashapp.Model{}
}
