package tokenrequest

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/oauth2"

	apierrs "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	restclient "k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/openshift/library-go/pkg/oauth/oauthdiscovery"
	"github.com/openshift/library-go/pkg/oauth/tokenrequest/challengehandlers"
)

const (
	// csrfTokenHeader is a marker header that indicates we are not a browser that got tricked into requesting basic auth
	// Corresponds to the header expected by basic-auth challenging authenticators
	// Copied from pkg/auth/authenticator/challenger/passwordchallenger/password_auth_handler.go
	csrfTokenHeader = "X-CSRF-Token"

	// Discovery endpoint for OAuth 2.0 Authorization Server Metadata
	// See IETF Draft:
	// https://tools.ietf.org/html/draft-ietf-oauth-discovery-04#section-2
	// Copied from pkg/cmd/server/origin/nonapiserver.go
	oauthMetadataEndpoint = "/.well-known/oauth-authorization-server"

	// openShiftCLIClientID is the name of the CLI OAuth client, copied from pkg/oauth/apiserver/auth.go
	openShiftCLIClientID = "openshift-challenging-client"

	// openShiftCLIBrowserClientID the name of the CLI client for logging in through a browser
	openShiftCLIBrowserClientID = "openshift-cli-client"

	// pkce_s256 is the S256 PKCE code challenge method per RFC7636
	pkce_s256 = "S256"

	// tokenResponseType is the implicit ("token") OAuth response type. It is not
	// supported directly by golang.org/x/oauth2, so it is set explicitly when needed.
	tokenResponseType = "token"

	// BasicAuthNoUsernameMessage will differentiate unauthorized errors from basic login with no username
	BasicAuthNoUsernameMessage = "BasicChallengeNoUsername"
)

type RequestTokenOptions struct {
	ClientConfig *restclient.Config
	Handler      challengehandlers.ChallengeHandler
	OAuthConfig  *oauth2.Config
	Issuer       string
	TokenFlow    bool

	// codeVerifier holds the PKCE code verifier for the OAuth code flow.
	// It is empty when PKCE is not used (token flow, or a server that does
	// not advertise S256 support).
	codeVerifier string

	// AuthorizationURLHandler defines how the authorization URL of the OAuth Code Grant flow
	// should be handled; for example use this function to take the URL and open it in a browser
	AuthorizationURLHandler AuthorizationURLHandlerFunc

	// LocalCallbackServer receives the callback once the user authorizes the request
	// as a redirect from the OAuth server, and exchanges the authorization code for an access token
	LocalCallbackServer *callbackServer
}

type AuthorizationURLHandlerFunc func(url *url.URL) error

// RequestTokenWithChallengeHandlers uses the cmd arguments to locate an openshift oauth server
// and attempts to authenticate with the OAuth code flow and challenge handling.
// It returns the access token if it gets one or an error if it does not.
func RequestTokenWithChallengeHandlers(clientCfg *restclient.Config, challengeHandlers ...challengehandlers.ChallengeHandler) (string, error) {
	o, err := NewRequestTokenOptions(clientCfg, false).WithChallengeHandlers(challengeHandlers...)
	if err != nil {
		return "", err
	}

	return o.RequestToken()
}

// RequestTokenWithLocalCallback will perform the OAuth authorization code grant flow to obtain an access token.
// authzURLHandler is used to forward the user to the OAuth server's parametrized authorization URL to
// retrieve the authorization code.
// It starts a localhost server on port `callbackPort` (random port if unspecified) to exchange the authorization code for an access token.
func RequestTokenWithLocalCallback(clientCfg *restclient.Config, authzURLHandler AuthorizationURLHandlerFunc, callbackPort int) (string, error) {
	o, err := NewRequestTokenOptions(clientCfg, false).WithLocalCallback(authzURLHandler, callbackPort)
	if err != nil {
		return "", err
	}

	return o.RequestToken()
}

func NewRequestTokenOptions(
	clientCfg *restclient.Config,
	tokenFlow bool,
) *RequestTokenOptions {

	return &RequestTokenOptions{
		ClientConfig: clientCfg,
		TokenFlow:    tokenFlow,
	}
}

// WithChallengeHandlers sets up the RequestTokenOptions with the provided challengeHandlers to be
// used in the OAuth code flow.
// If RequestTokenOptions.OAuthConfig is nil, it will be defaulted using SetDefaultOAuthConfig.
// The caller is responsible for setting up the entire OAuthConfig if the value is not nil.
func (o *RequestTokenOptions) WithChallengeHandlers(challengeHandlers ...challengehandlers.ChallengeHandler) (*RequestTokenOptions, error) {
	var handler challengehandlers.ChallengeHandler
	if len(challengeHandlers) == 1 {
		handler = challengeHandlers[0]
	} else {
		handler = challengehandlers.NewMultiHandler(challengeHandlers...)
	}
	o.Handler = handler

	if o.OAuthConfig == nil {
		if err := o.SetDefaultOAuthConfig(openShiftCLIClientID, nil); err != nil {
			return nil, err
		}
	}

	return o, nil
}

// WithLocalCallback sets up the RequestTokenOptions with an AuthorizationURLHanderFunc and an
// unstarted local callback server on the specified port.
// If RequestTokenOptions.OAuthConfig is nil, it will be defaulted using SetDefaultOAuthConfig.
// The caller is responsible for setting up the entire OAuthConfig if the value is not nil.
func (o *RequestTokenOptions) WithLocalCallback(handleAuthzURL AuthorizationURLHandlerFunc, localCallbackPort int) (*RequestTokenOptions, error) {
	var err error
	o.AuthorizationURLHandler = handleAuthzURL
	o.LocalCallbackServer, err = newCallbackServer(localCallbackPort)
	if err != nil {
		return nil, err
	}

	if o.OAuthConfig == nil {
		redirectUrl := fmt.Sprintf("http://%s/callback", o.LocalCallbackServer.ListenAddr())
		if err := o.SetDefaultOAuthConfig(openShiftCLIBrowserClientID, &redirectUrl); err != nil {
			return nil, err
		}
	}

	return o, nil
}

// SetDefaultOsinConfig overwrites RequestTokenOptions.OAuthConfig with the default CLI
// OAuth client and PKCE support if the server supports S256 / a code flow is being used
//
// Deprecated: Use RequestTokenOptions.SetDefaultOAuthConfig
func (o *RequestTokenOptions) SetDefaultOsinConfig(clientID string, redirectURL *string) error {
	return o.SetDefaultOAuthConfig(clientID, redirectURL)
}

// SetDefaultOAuthConfig overwrites RequestTokenOptions.OAuthConfig with the default CLI
// OAuth client and PKCE support if the server supports S256 / a code flow is being used
func (o *RequestTokenOptions) SetDefaultOAuthConfig(clientID string, redirectURL *string) error {
	if o.OAuthConfig != nil {
		return fmt.Errorf("oauth config is already set to: %#v", *o.OAuthConfig)
	}

	// get the OAuth metadata directly from the api server
	// we only want to use the ca data from our config
	rt, err := restclient.TransportFor(o.ClientConfig)
	if err != nil {
		return err
	}

	requestURL := strings.TrimRight(o.ClientConfig.Host, "/") + oauthMetadataEndpoint
	resp, err := request(rt, requestURL, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("couldn't get %v: unexpected response status %v", requestURL, resp.StatusCode)
	}

	metadata := &oauthdiscovery.OauthAuthorizationServerMetadata{}
	if err := json.NewDecoder(resp.Body).Decode(metadata); err != nil {
		return err
	}

	// use the metadata to build the oauth2 config.
	// AuthStyleInHeader sends the client id via HTTP Basic auth (with an empty
	// secret), matching the historical osincli behavior and avoiding the extra
	// token request that oauth2's auth-style auto-detection would otherwise make.
	config := &oauth2.Config{
		ClientID: clientID,
		Endpoint: oauth2.Endpoint{
			AuthURL:   metadata.AuthorizationEndpoint,
			TokenURL:  metadata.TokenEndpoint,
			AuthStyle: oauth2.AuthStyleInHeader,
		},
		RedirectURL: oauthdiscovery.OpenShiftOAuthTokenImplicitURL(metadata.Issuer),
	}

	if redirectURL != nil {
		config.RedirectURL = *redirectURL
	}

	if !o.TokenFlow && slices.Contains(metadata.CodeChallengeMethodsSupported, pkce_s256) {
		o.codeVerifier = oauth2.GenerateVerifier()
	}

	o.OAuthConfig = config
	o.Issuer = metadata.Issuer
	return nil
}

// RequestToken decides on how to perform the token request based on the configured
// RequestTokenOptions object and performs the request.
// It returns the access token if it gets one, or an error if it does not.
// It should only be invoked once on a given RequestTokenOptions instance.
func (o *RequestTokenOptions) RequestToken() (string, error) {

	switch {
	case o.LocalCallbackServer != nil:
		return o.requestTokenWithLocalCallback()

	case o.Handler != nil:
		return o.requestTokenWithChallengeHandlers()

	default:
		return "", fmt.Errorf("no challenge handlers or localhost callback server were provided")
	}
}

// requestTokenWithChallengeHandlers performs the OAuth code flow using the configured
// challenge handlers.
// It returns the access token if it gets one, or an error if it does not.
// The Handler held by the options is released as part of this call.
func (o *RequestTokenOptions) requestTokenWithChallengeHandlers() (string, error) {
	defer func() {
		// Always release the handler
		if err := o.Handler.Release(); err != nil {
			// Release errors shouldn't fail the token request, just log
			klog.V(4).Infof("error releasing handler: %v", err)
		}
	}()

	rt, ctx, authorizeURL, err := o.newOauthClient()
	if err != nil {
		return "", err
	}

	var oauthTokenFunc func(redirectURL string) (accessToken string, oauthError error)
	if o.TokenFlow {
		// access_token in fragment or error parameter
		oauthTokenFunc = oauthTokenFlow
	} else {
		// code or error parameter
		oauthTokenFunc = func(redirectURL string) (accessToken string, oauthError error) {
			return o.oauthCodeFlow(ctx, redirectURL)
		}
	}

	// requestURL holds the current URL to make requests to. This can change if the server responds with a redirect
	requestURL := authorizeURL.String()
	// requestHeaders holds additional headers to add to the request. This can be changed by o.Handlers
	requestHeaders := http.Header{}
	// requestedURLSet/requestedURLList hold the URLs we have requested, to prevent redirect loops. Gets reset when a challenge is handled.
	requestedURLSet := sets.New[string]()
	requestedURLList := []string{}
	handledChallenge := false

	for {
		// Make the request
		resp, err := request(rt, requestURL, requestHeaders)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusUnauthorized {
			if len(resp.Header.Get("WWW-Authenticate")) > 0 {
				if !o.Handler.CanHandle(resp.Header) {
					return "", apierrs.NewUnauthorized("unhandled challenge")
				}
				// Handle the challenge
				newRequestHeaders, shouldRetry, err := o.Handler.HandleChallenge(requestURL, resp.Header)
				if err != nil {
					if _, ok := err.(*challengehandlers.BasicAuthNoUsernameError); ok {
						tokenPromptErr := apierrs.NewUnauthorized(BasicAuthNoUsernameMessage)
						klog.V(2).Infof("%v", err)
						tokenPromptErr.ErrStatus.Details = &metav1.StatusDetails{
							Causes: []metav1.StatusCause{
								{Message: fmt.Sprintf(
									"You must obtain an API token by visiting %s/request\n\n%s",
									o.OAuthConfig.Endpoint.TokenURL,
									`Alternatively, use "oc login --web" to login via your browser. See "oc login --help" for more information.`,
								)},
							},
						}
						return "", tokenPromptErr
					}
					return "", err
				}
				if !shouldRetry {
					return "", apierrs.NewUnauthorized("challenger chose not to retry the request")
				}
				// Remember if we've ever handled a challenge
				handledChallenge = true

				// Reset request set/list. Since we're setting different headers, it is legitimate to request the same urls
				requestedURLSet = sets.New[string]()
				requestedURLList = []string{}
				// Use the response to the challenge as the new headers
				requestHeaders = newRequestHeaders
				continue
			}

			// Unauthorized with no challenge
			unauthorizedError := apierrs.NewUnauthorized("")
			// Attempt to read body content and include as an error detail
			if details, err := io.ReadAll(resp.Body); err == nil && len(details) > 0 {
				unauthorizedError.ErrStatus.Details = &metav1.StatusDetails{
					Causes: []metav1.StatusCause{
						{Message: string(details)},
					},
				}
			}

			return "", unauthorizedError
		}

		// if we've ever handled a challenge, see if the handler also considers the interaction complete.
		// this is required for negotiate flows with mutual authentication.
		if handledChallenge {
			if err := o.Handler.CompleteChallenge(requestURL, resp.Header); err != nil {
				return "", err
			}
		}

		if resp.StatusCode == http.StatusFound {
			redirectURL := resp.Header.Get("Location")

			// OAuth response case
			accessToken, err := oauthTokenFunc(redirectURL)
			if err != nil {
				return "", err
			}
			if len(accessToken) > 0 {
				return accessToken, nil
			}

			// Non-OAuth response, just follow the URL
			// add to our list of redirects
			requestedURLList = append(requestedURLList, redirectURL)
			// detect loops
			if !requestedURLSet.Has(redirectURL) {
				requestedURLSet.Insert(redirectURL)
				requestURL = redirectURL
				continue
			}
			return "", apierrs.NewInternalError(fmt.Errorf("redirect loop: %s", strings.Join(requestedURLList, " -> ")))
		}

		// Unknown response
		return "", apierrs.NewInternalError(fmt.Errorf("unexpected response: %d", resp.StatusCode))
	}
}

// requestTokenWithLocalCallback performs the OAuth authorization code grant flow.
// It will start the local callback server, invoke the authorization URL handler,
// and exchange the code for an access token. Once done, it will also shut down
// the callback server.
// It returns the access token if it gets one, or an error if it does not.
func (o *RequestTokenOptions) requestTokenWithLocalCallback() (string, error) {

	_, ctx, authorizeURL, err := o.newOauthClient()
	if err != nil {
		return "", err
	}

	o.LocalCallbackServer.SetCallbackHandler(func(callback *http.Request) (string, error) {
		// once the redirect callback is received, use it to request an access token
		// from the oauth server
		return o.requestAccessToken(ctx, callback)
	})

	go func() { o.LocalCallbackServer.Start() }()
	defer func() { o.LocalCallbackServer.Shutdown(context.Background()) }()

	if err := o.AuthorizationURLHandler(authorizeURL); err != nil {
		return "", err
	}

	result := <-o.LocalCallbackServer.resultChan
	if result.err != nil {
		return "", result.err
	}

	return result.token, nil
}

// newOauthClient assembles the pieces shared by both token-request flows: a
// transport that trusts the system roots (so we can talk to an external OAuth
// server whose cert isn't in the kubeconfig CA bundle), a context carrying that
// transport for golang.org/x/oauth2's token exchange, and the authorization URL
// for the configured flow.
func (o *RequestTokenOptions) newOauthClient() (http.RoundTripper, context.Context, *url.URL, error) {
	// we are going to use this transport to talk
	// with a server that may not be the api server
	// thus we need to include the system roots
	// in our ca data otherwise an external
	// oauth server with a valid cert will fail with
	// error: x509: certificate signed by unknown authority
	// a nil root pool means the system trust bundle is used
	rt, err := transportWithSystemRoots(o.Issuer, o.ClientConfig)
	if err != nil {
		return nil, nil, nil, err
	}

	if err := o.validateOAuthConfig(); err != nil {
		return nil, nil, nil, err
	}

	authorizeURL, err := o.authorizeURL()
	if err != nil {
		return nil, nil, nil, err
	}

	return rt, oauthHTTPContext(rt), authorizeURL, nil
}

// validateOAuthConfig rejects an OAuth client that is missing required
// configuration, preserving the check osincli.NewClient performed before the
// migration (golang.org/x/oauth2 does not validate the config itself).
func (o *RequestTokenOptions) validateOAuthConfig() error {
	if o.OAuthConfig == nil ||
		o.OAuthConfig.ClientID == "" ||
		o.OAuthConfig.Endpoint.AuthURL == "" ||
		o.OAuthConfig.Endpoint.TokenURL == "" ||
		o.OAuthConfig.RedirectURL == "" {
		return errors.New("missing configuration")
	}

	if _, err := url.Parse(o.OAuthConfig.Endpoint.AuthURL); err != nil {
		return err
	}
	if _, err := url.Parse(o.OAuthConfig.Endpoint.TokenURL); err != nil {
		return err
	}
	return nil
}

// authorizeURL builds the OAuth authorization URL for the configured flow.
func (o *RequestTokenOptions) authorizeURL() (*url.URL, error) {
	var opts []oauth2.AuthCodeOption
	switch {
	case o.TokenFlow:
		// the implicit "token" flow is not directly supported by
		// golang.org/x/oauth2 (Config.AuthCodeURL hardcodes response_type=code),
		// so override the response type explicitly.
		opts = append(opts, oauth2.SetAuthURLParam("response_type", tokenResponseType))
	case o.codeVerifier != "":
		// add the PKCE code challenge derived from the verifier
		opts = append(opts, oauth2.S256ChallengeOption(o.codeVerifier))
	}

	// an empty state preserves the historical behavior of not sending a state parameter
	return url.Parse(o.OAuthConfig.AuthCodeURL("", opts...))
}

// oauthHTTPContext returns a context carrying the HTTP client that
// golang.org/x/oauth2 should use for the token exchange.
func oauthHTTPContext(rt http.RoundTripper) context.Context {
	return context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: &tokenExchangeTransport{delegate: rt}})
}

// tokenExchangeTransport restores two behaviors of the previous osincli-based
// token exchange that golang.org/x/oauth2 does not provide:
//
//   - it advertises "Accept: application/json" on the token request, and
//   - it treats a token response whose body is JSON but is labeled "text/plain"
//     or "application/x-www-form-urlencoded" as JSON.
//
// osincli always sent "Accept: application/json" and always parsed the token
// response as JSON regardless of the advertised Content-Type. golang.org/x/oauth2
// sends no Accept header and selects its parser from the response Content-Type
// (parsing "text/plain" and "application/x-www-form-urlencoded" as a URL-encoded
// form). Preserving the old behavior keeps the migration compatible with token
// endpoints that relied on it.
// maxTokenResponseBytes caps how much of the token response we buffer when
// re-labeling a form-style body. It matches the 1 MiB limit that
// golang.org/x/oauth2 applies when reading the token response, so our read passes
// through exactly the bytes x/oauth2 would otherwise have read itself.
const maxTokenResponseBytes = 1024 * 1024 // 1 MiB

type tokenExchangeTransport struct {
	delegate http.RoundTripper
}

func (t *tokenExchangeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Accept", "application/json")

	resp, err := t.delegate.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	// golang.org/x/oauth2 parses "text/plain" and "application/x-www-form-urlencoded"
	// responses as URL-encoded forms. osincli instead always decoded the token response
	// as JSON regardless of the Content-Type, so if such a body is valid JSON, relabel
	// it as JSON to preserve that behavior. A body that is not valid JSON is left
	// untouched so x/oauth2's native form handling still applies.
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType != "text/plain" && mediaType != "application/x-www-form-urlencoded" {
		return resp, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if json.Valid(body) {
		resp.Header.Set("Content-Type", "application/json")
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// oauthTokenFlow attempts to extract an OAuth token from location's fragment's access_token value.
// It only returns an error if something "impossible" happens (location is not a valid URL) or a definite
// OAuth error is contained in the location URL.  No error is returned if location does not contain a token.
// It is assumed that location was not part of the OAuth flow; it was a redirect that the client needs to follow
// as part of the challenge flow (an authenticating proxy for example) and not a redirect step in the OAuth flow.
func oauthTokenFlow(location string) (string, error) {
	u, err := url.Parse(location)
	if err != nil {
		return "", err
	}

	if oauthErr := oauthErrFromValues(u.Query()); oauthErr != nil {
		return "", oauthErr
	}

	// Grab the raw fragment ourselves, since the stdlib URL parsing decodes parts of it
	fragment := ""
	if parts := strings.SplitN(location, "#", 2); len(parts) == 2 {
		fragment = parts[1]
	}
	fragmentValues, err := url.ParseQuery(fragment)
	if err != nil {
		return "", err
	}

	return fragmentValues.Get("access_token"), nil
}

// oauthCodeFlow performs the OAuth code flow if location has a code parameter.
// It only returns an error if something "impossible" happens (location is not a valid URL)
// or a definite OAuth error is encountered during the code flow.  Other errors are assumed to be caused
// by location not being part of the OAuth flow; it was a redirect that the client needs to follow as part
// of the challenge flow (an authenticating proxy for example) and not a redirect step in the OAuth flow.
func (o *RequestTokenOptions) oauthCodeFlow(ctx context.Context, location string) (string, error) {
	// Make a request out of the URL so we can extract data from its query parameters
	req, err := http.NewRequest(http.MethodGet, location, nil)
	if err != nil {
		return "", err
	}

	// oauthCodeFlow may be handed an arbitrary redirect (e.g. from an authenticating
	// proxy) that is not part of the OAuth flow. Matching the pre-migration behavior,
	// a ParseForm error is not fatal: ParseForm still populates req.Form with whatever
	// parsed, so we continue and let the checks below decide whether this is the OAuth
	// redirect (and otherwise the caller keeps following the redirect). The redirect
	// URL is not logged because it may carry an authorization code.
	if err := req.ParseForm(); err != nil {
		klog.V(4).Infof("ignoring unparseable redirect query: %v", err)
	}
	if oauthErr := oauthErrFromValues(req.Form); oauthErr != nil {
		return "", oauthErr
	}
	if len(req.Form.Get("code")) == 0 {
		return "", nil // no code parameter so this is not part of the OAuth flow
	}

	return o.exchangeCode(ctx, req.Form.Get("code"))
}

// requestAccessToken extracts the authorization code from the callback request and
// exchanges it for an access token. Unlike oauthCodeFlow, a missing code is treated as
// an error since the request is known to be the OAuth redirect callback.
func (o *RequestTokenOptions) requestAccessToken(ctx context.Context, req *http.Request) (string, error) {
	if err := req.ParseForm(); err != nil {
		return "", err
	}
	if oauthErr := oauthErrFromValues(req.Form); oauthErr != nil {
		return "", oauthErr
	}
	code := req.Form.Get("code")
	if len(code) == 0 {
		return "", errors.New("Requested parameter not sent")
	}

	return o.exchangeCode(ctx, code)
}

// exchangeCode exchanges an authorization code for an access token, including the PKCE
// code verifier when one was generated.
func (o *RequestTokenOptions) exchangeCode(ctx context.Context, code string) (string, error) {
	var opts []oauth2.AuthCodeOption
	if o.codeVerifier != "" {
		opts = append(opts, oauth2.VerifierOption(o.codeVerifier))
	}

	token, err := o.OAuthConfig.Exchange(ctx, code, opts...)
	if err != nil {
		return "", oauth2ToError(err)
	}

	return token.AccessToken, nil
}

// oauth2ToError creates a better error message for *oauth2.RetrieveError
func oauth2ToError(err error) error {
	var retrieveErr *oauth2.RetrieveError
	// Only rewrite the error when the server returned a structured OAuth error.
	// A RetrieveError with an empty ErrorCode means the token endpoint failed
	// without an OAuth error body (e.g. a 5xx or proxy error); returning it
	// unchanged preserves its status and response details for troubleshooting.
	if errors.As(err, &retrieveErr) && retrieveErr.ErrorCode != "" {
		return createOAuthError(retrieveErr.ErrorCode, retrieveErr.ErrorDescription)
	}
	return err
}

func oauthErrFromValues(values url.Values) error {
	if errorCode := values.Get("error"); len(errorCode) > 0 {
		errorDescription := values.Get("error_description")
		return createOAuthError(errorCode, errorDescription)
	}
	return nil
}

func createOAuthError(errorCode, errorDescription string) error {
	return fmt.Errorf("%s %s", errorCode, errorDescription)
}

func request(rt http.RoundTripper, requestURL string, requestHeaders http.Header) (*http.Response, error) {
	// Build the request
	req, err := http.NewRequest(http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range requestHeaders {
		req.Header[k] = v
	}
	req.Header.Set(csrfTokenHeader, "1")

	// Make the request
	return rt.RoundTrip(req)
}

func transportWithSystemRoots(issuer string, clientConfig *restclient.Config) (http.RoundTripper, error) {
	return transportWithRoots(issuer, clientConfig, nil)
}

// transportWithRoots tries to retrieve the serving certificate from the
// issuer, validates it against the system roots and if the validation passes,
// returns transport using just system roots, otherwise it returns a transport
// that uses the CA from kubeconfig
//
// roots is the pool the serving certificate is validated against; nil means the
// system trust bundle (or the platform verifier). It is a parameter, rather than
// always being nil, so that tests can exercise the path where validation succeeds
// without depending on the trust store of the machine running them.
func transportWithRoots(issuer string, clientConfig *restclient.Config, roots *x509.CertPool) (http.RoundTripper, error) {
	issuerURL, err := url.Parse(issuer)
	if err != nil {
		return nil, err
	}

	port := issuerURL.Port()
	if len(port) == 0 {
		port = "443"
	}

	// perform the retrieval with insecure transport, otherwise oauth-server
	// logs remote tls error which is confusing during troubleshooting
	client := http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{
				Certificates:       []tls.Certificate{},
				InsecureSkipVerify: true,
				ServerName:         issuerURL.Hostname(),
			},
		},
	}

	resp, err := client.Head(issuer)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()

	_, err = verifyServerCertChain(issuerURL.Hostname(), resp.TLS.PeerCertificates, roots)

	switch err.(type) {
	case nil:
		// copy the config so we can freely mutate it
		configWithSystemRoots := restclient.CopyConfig(clientConfig)

		// explicitly unset CA cert information
		// this will make the transport use the system roots or OS specific verification
		// this is required to have reasonable behavior on windows (cannot get system roots)
		// in general there is no good with to say "I want system roots plus this CA bundle"
		// so we just try system roots first before using the kubeconfig CA bundle
		configWithSystemRoots.CAFile = ""
		configWithSystemRoots.CAData = nil

		// no error meaning the system roots work with the OAuth server
		klog.V(4).Info("using system roots as no error was encountered")
		return restclient.TransportFor(configWithSystemRoots)
	case x509.UnknownAuthorityError, x509.HostnameError, x509.CertificateInvalidError, x509.SystemRootsError,
		tls.RecordHeaderError, *net.OpError:
		// fallback to the CA in the kubeconfig since the system roots did not work
		// we are very broad on the errors here to avoid failing when we should fallback
		klog.V(4).Infof("falling back to kubeconfig CA due to possible x509 error: %v", err)
		return restclient.TransportFor(clientConfig)
	default:
		switch err {
		case io.EOF, io.ErrUnexpectedEOF, io.ErrNoProgress:
			// also fallback on various io errors
			klog.V(4).Infof("falling back to kubeconfig CA due to possible IO error: %v", err)
			return restclient.TransportFor(clientConfig)
		}
		// could be string based x509 error...
		err = convertErrorIfUnknownX509(runtime.GOOS, err)
		var target unknownX509VerificationError
		if errors.As(err, &target) {
			klog.V(4).Infof("falling back to kubeconfig CA due to possible unknown x509 error: %v", err)
			return restclient.TransportFor(clientConfig)
		}
		// unknown error, fail (ideally should never occur)
		klog.V(4).Infof("unexpected error during system roots probe: %v", err)
		return nil, err
	}
}

// verifyServerCertChain performs validation of a certificate chain against
// roots. A nil roots pool means the system trust bundle (or, on platforms that
// have one, the platform verifier) is used.
func verifyServerCertChain(dnsName string, chain []*x509.Certificate, roots *x509.CertPool) ([][]*x509.Certificate, error) {
	if len(chain) == 0 {
		return nil, fmt.Errorf("the server presented an empty certificate chain")
	}
	intermediates := x509.NewCertPool()

	for _, c := range chain[1:] {
		intermediates.AddCert(c)
	}

	return chain[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		DNSName:       dnsName,
	})
}

// convertErrorIfUnknownX509 normalizes certificate verification errors on macOS.
// root_darwin.go in the Go standard library has insufficient typed errors for the
// macOS platform, leading to a generic string based "x509:" error rather than a
// typed one. This wraps such an error in an unknownX509VerificationError so callers
// can react to it the same way they do on Linux/Windows (e.g. falling back to the
// kubeconfig CA), keeping the approach consistent across platforms. The original
// error is preserved and remains recoverable via errors.Unwrap/errors.Is.
//
// goos is passed in (rather than read from runtime.GOOS) so the darwin branch can
// be exercised in tests regardless of the platform they run on.
// https://github.com/golang/go/blob/5a6340ff28c87e099f33c941e3d73e50d715ddf7/src/crypto/x509/root_darwin.go#L74
func convertErrorIfUnknownX509(goos string, err error) error {
	if goos == "darwin" && err != nil && strings.HasPrefix(err.Error(), "x509:") {
		return unknownX509VerificationError{err}
	}
	return err
}

// unknownX509VerificationError wraps an opaque, string based x509 verification
// error (see convertErrorIfUnknownX509) so it can be matched by type while still
// preserving the underlying error.
type unknownX509VerificationError struct{ error }

func (e unknownX509VerificationError) Unwrap() error { return e.error }
