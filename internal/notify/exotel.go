package notify

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
)

const exotelDefaultSubdomain = "api.exotel.com"

// exotelAuth holds the settings every exotel_* channel shares.
type exotelAuth struct {
	SID      string `yaml:"sid"`
	APIKey   string `yaml:"api_key"`
	APIToken string `yaml:"api_token"`
	// Subdomain is the API host: api.exotel.com (Singapore, default) or
	// api.in.exotel.com (Mumbai), as shown in the Exotel dashboard.
	Subdomain string `yaml:"subdomain"`
	// APIBase overrides https://{subdomain}, for testing or regional endpoints.
	APIBase string `yaml:"api_base"`
}

type exotelAPI struct {
	base   string
	sid    string
	key    string
	token  string
	client *http.Client
}

var hostnameRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

func newExotelAPI(a exotelAuth, env Env) (exotelAPI, error) {
	if err := required([2]string{"sid", a.SID}, [2]string{"api_key", a.APIKey}, [2]string{"api_token", a.APIToken}); err != nil {
		return exotelAPI{}, err
	}
	if a.Subdomain != "" && a.APIBase != "" {
		return exotelAPI{}, errors.New("set either subdomain or api_base, not both")
	}
	sub := a.Subdomain
	if sub == "" {
		sub = exotelDefaultSubdomain
	}
	if !hostnameRe.MatchString(sub) {
		return exotelAPI{}, errors.New("subdomain must be a host name like api.exotel.com or api.in.exotel.com")
	}
	base, err := apiBase(a.APIBase, "https://"+sub)
	if err != nil {
		return exotelAPI{}, err
	}
	return exotelAPI{base: base, sid: a.SID, key: a.APIKey, token: a.APIToken, client: httpClient(env)}, nil
}

// post sends form to /v1/Accounts/{sid}/{resource}, e.g. "Sms/send.json".
func (e exotelAPI) post(ctx context.Context, resource string, form url.Values) error {
	endpoint := e.base + "/v1/Accounts/" + url.PathEscape(e.sid) + "/" + resource
	return postForm(ctx, e.client, "exotel", endpoint, e.key, e.token, form)
}
