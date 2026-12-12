package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// Page represents a browser page/tab with high-level interaction methods
type Page struct {
	owned             bool
	ctx               context.Context
	cancel            context.CancelFunc
	targetID          target.ID
	browser           *Browser
	networkManager    *NetworkManager
	stabilityDetector *StabilityDetector
	webSocketMonitor  *WebSocketMonitor
}

// NewPage creates a new page in the browser
func (b *Browser) NewPage() (*Page, error) {
	if b.ctx == nil {
		return nil, errors.New("browser not launched")
	}

	// Create new tab
	newCtx, cancel := chromedp.NewContext(b.ctx)

	p := &Page{
		owned:   true,
		ctx:     newCtx,
		cancel:  cancel,
		browser: b,
	}

	// Navigate to blank page to initialize
	if err := chromedp.Do(p.ctx, chromedp.Navigate("about:blank")); err != nil {
		cancel()
		return nil, fmt.Errorf("initializing page: %w", err)
	}
	p.networkManager = NewNetworkManager(p)
	if err := p.networkManager.Monitor(); err != nil {
		cancel()
		return nil, err
	}

	return p, nil
}

// AttachToTarget attaches to an existing tab/page by target ID
func (b *Browser) AttachToTarget(targetID string) (*Page, error) {
	if b.ctx == nil {
		return nil, errors.New("browser not launched")
	}

	// Get target info
	targets, err := b.targets()
	if err != nil {
		return nil, fmt.Errorf("getting targets: %w", err)
	}

	var targetInfo *target.Info
	for _, t := range targets {
		if string(t.TargetID) == targetID {
			targetInfo = t
			break
		}
	}

	if targetInfo == nil {
		return nil, fmt.Errorf("target not found: %s", targetID)
	}

	// Create context for the target
	ctx, cancel := chromedp.NewContext(b.ctx, chromedp.WithTargetID(target.ID(targetID)), chromedp.WithDetachOnCancel())

	p := &Page{
		ctx:      ctx,
		cancel:   cancel,
		targetID: target.ID(targetID),
		browser:  b,
	}
	p.networkManager = NewNetworkManager(p)
	if err := p.networkManager.Monitor(); err != nil {
		cancel()
		return nil, err
	}

	return p, nil
}

// Pages attaches to and returns all pages in the browser. Each page holds
// a CDP session and network monitor; call Detach on pages the caller does
// not keep.
func (b *Browser) Pages() ([]*Page, error) {
	if b.ctx == nil {
		return nil, errors.New("browser not launched")
	}

	targets, err := b.targets()
	if err != nil {
		return nil, fmt.Errorf("getting targets: %w", err)
	}

	var pages []*Page
	for _, t := range targets {
		if t.Type == "page" {
			p, err := b.AttachToTarget(string(t.TargetID))
			if err != nil {
				continue
			}
			pages = append(pages, p)
		}
	}

	return pages, nil
}

func (b *Browser) targets() ([]*target.Info, error) {
	return chromedp.Targets(b.ctx)
}

// Context returns the page's context
func (p *Page) Context() context.Context {
	return p.ctx
}

// Close closes the page, including a page attached from an existing browser.
// Canceling the attachment context alone only detaches a borrowed page.
func (p *Page) Close() error {
	if p.cancel == nil {
		return nil
	}
	if p.owned {
		return chromedp.Cancel(p.ctx)
	}
	defer p.cancel()
	c := chromedp.FromContext(p.ctx)
	if c == nil || c.Target == nil || c.Browser == nil {
		return errors.New("page is not attached")
	}
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	if _, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: c.Target.TargetID}); err != nil {
		return fmt.Errorf("close page: %w", err)
	}
	return nil
}

// Detach releases the CDP session of a page obtained from AttachToTarget
// or Pages without closing its tab. It does nothing for a page created by
// NewPage; use Close for those.
func (p *Page) Detach() {
	if p.owned || p.cancel == nil {
		return
	}
	p.cancel()
}

// Navigate navigates to a URL
func (p *Page) Navigate(url string, opts ...NavigateOption) error {
	options := &NavigateOptions{
		Timeout:   30 * time.Second,
		WaitUntil: "load",
	}

	for _, opt := range opts {
		opt(options)
	}

	ctx, cancel := context.WithTimeout(p.ctx, options.Timeout)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(normalizeNavigateURL(url))); err != nil {
		return fmt.Errorf("navigating: %w", err)
	}

	// Wait for load state
	switch options.WaitUntil {
	case "domcontentloaded":
		if err := chromedp.Do(ctx, chromedp.WaitReady("body")); err != nil {
			return fmt.Errorf("waiting for DOM: %w", err)
		}
	case "networkidle":
		// Wait for network idle using the stability detector.
		if err := p.WaitForLoadState(ctx, LoadStateNetworkIdle); err != nil {
			return fmt.Errorf("waiting for network idle: %w", err)
		}
	case "stable":
		// Wait for full page stability (network, DOM, resources)
		if err := p.WaitForStability(ctx, nil); err != nil {
			return fmt.Errorf("waiting for page stability: %w", err)
		}
	default: // "load"
		// Default chromedp behavior
	}

	return nil
}

// Title returns the page title
func (p *Page) Title() (string, error) {
	title, err := chromedp.Run(p.ctx, chromedp.Title())
	if err != nil {
		return "", fmt.Errorf("getting title: %w", err)
	}
	return title, nil
}

// URL returns the current URL
func (p *Page) URL() (string, error) {
	url, err := chromedp.Run(p.ctx, chromedp.Location())
	if err != nil {
		return "", fmt.Errorf("getting URL: %w", err)
	}
	return url, nil
}

// Content returns the page HTML
func (p *Page) Content() (string, error) {
	html, err := chromedp.Run(p.ctx, chromedp.OuterHTML("html"))
	if err != nil {
		return "", fmt.Errorf("getting content: %w", err)
	}
	return html, nil
}

// Click clicks an element
func (p *Page) Click(selector string, opts ...ClickOption) error {
	options := &ClickOptions{
		Button:  "left",
		Count:   1,
		Delay:   0,
		Timeout: 30 * time.Second,
	}

	for _, opt := range opts {
		opt(options)
	}

	ctx, cancel := context.WithTimeout(p.ctx, options.Timeout)
	defer cancel()

	// Wait for element and click
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(selector),
		chromedp.Click(selector),
	); err != nil {
		return fmt.Errorf(fmt.Sprintf("clicking %s", selector)+": %w", err)
	}

	return nil
}

// Type types text into an element
func (p *Page) Type(selector string, text string, opts ...TypeOption) error {
	options := &TypeOptions{
		Delay:   0,
		Timeout: 30 * time.Second,
	}

	for _, opt := range opts {
		opt(options)
	}

	ctx, cancel := context.WithTimeout(p.ctx, options.Timeout)
	defer cancel()

	// Clear existing text and type new text
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(selector),
		chromedp.Clear(selector),
		chromedp.SendKeys(selector, text),
	); err != nil {
		return fmt.Errorf(fmt.Sprintf("typing into %s", selector)+": %w", err)
	}

	return nil
}

// WaitForSelector waits for a selector to appear
func (p *Page) WaitForSelector(selector string, opts ...WaitOption) error {
	options := &WaitOptions{
		State:   "visible",
		Timeout: 30 * time.Second,
	}

	for _, opt := range opts {
		opt(options)
	}

	ctx, cancel := context.WithTimeout(p.ctx, options.Timeout)
	defer cancel()

	switch options.State {
	case "attached":
		return chromedp.Do(ctx, chromedp.WaitReady(selector))
	case "visible":
		return chromedp.Do(ctx, chromedp.WaitVisible(selector))
	case "hidden":
		return chromedp.Do(ctx, chromedp.WaitNotVisible(selector))
	case "detached":
		return chromedp.Do(ctx, chromedp.WaitNotPresent(selector))
	default:
		return fmt.Errorf("unknown state: %s", options.State)
	}
}

// Evaluate evaluates JavaScript in the page context
func (p *Page) Evaluate(expression string, result interface{}) error {
	if result == nil {
		// No return value expected
		return chromedp.Do(p.ctx, chromedp.Evaluate[chromedp.Void](expression))
	}
	if dst, ok := result.(**runtime.RemoteObject); ok {
		v, err := chromedp.Run(p.ctx, chromedp.Evaluate[*runtime.RemoteObject](expression))
		if err == nil {
			*dst = v
		}
		return err
	}
	obj, err := chromedp.Run(p.ctx, chromedp.Evaluate[*runtime.RemoteObject](expression, chromedp.EvalAsValue))
	if err != nil {
		return err
	}
	if dst, ok := result.(*[]byte); ok {
		*dst = obj.Value
		return nil
	}
	data := obj.Value
	if len(data) == 0 || string(data) == "null" {
		if dst := reflect.ValueOf(result); dst.Kind() == reflect.Pointer && !dst.IsNil() {
			switch dst.Elem().Kind() {
			case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface:
			default:
				if obj.Type == runtime.RemoteObjectTypeUndefined {
					return chromedp.ErrJSUndefined
				}
				return chromedp.ErrJSNull
			}
		}
		data = []byte("null")
	}
	return json.Unmarshal(data, result)
}

// EvaluateHandle evaluates JavaScript and returns a handle
func (p *Page) EvaluateHandle(expression string) (*runtime.RemoteObject, error) {
	obj, err := chromedp.Run(p.ctx, chromedp.EvaluateAsDevTools[*runtime.RemoteObject](expression))
	if err != nil {
		return nil, fmt.Errorf("evaluating handle: %w", err)
	}
	return obj, nil
}

// Screenshot takes a screenshot
func (p *Page) Screenshot(opts ...ScreenshotOption) ([]byte, error) {
	options := &ScreenshotOptions{
		FullPage: false,
		Quality:  90,
		Type:     "png",
	}

	for _, opt := range opts {
		opt(options)
	}

	var action chromedp.Action[[]byte]

	if options.FullPage {
		quality := options.Quality
		if options.Type == "png" {
			quality = 100
		}
		action = chromedp.FullScreenshot(int(quality))
	} else if options.Selector != "" {
		action = chromedp.Screenshot(options.Selector, chromedp.NodeVisible)
	} else {
		action = chromedp.CaptureScreenshot()
	}

	buf, err := chromedp.Run(p.ctx, action)
	if err != nil {
		return nil, fmt.Errorf("taking screenshot: %w", err)
	}

	return buf, nil
}

// PDF generates a PDF of the current page.
//
// The zero margin values mean Chrome's default of 0.4in; pass WithPDFMargins
// to change them, including to zero.
func (p *Page) PDF(opts ...PDFOption) ([]byte, error) {
	const defaultMargin = 0.4 // inches, matching Chrome

	options := &PDFOptions{
		Format:          "letter",
		Landscape:       false,
		Scale:           1.0,
		PrintBackground: true,
		MarginTop:       defaultMargin,
		MarginBottom:    defaultMargin,
		MarginLeft:      defaultMargin,
		MarginRight:     defaultMargin,
	}

	for _, opt := range opts {
		opt(options)
	}

	var size PaperSize
	if options.Format != "" {
		var err error
		size, err = ParsePaperSize(options.Format)
		if err != nil {
			return nil, fmt.Errorf("generating PDF: %w", err)
		}
	}

	params := page.PrintToPDFParams{
		PrintBackground: &options.PrintBackground,
		Scale:           options.Scale,
		Landscape:       &options.Landscape,
		MarginTop:       &options.MarginTop,
		MarginBottom:    &options.MarginBottom,
		MarginLeft:      &options.MarginLeft,
		MarginRight:     &options.MarginRight,
	}
	if size.Width > 0 && size.Height > 0 {
		params.PaperWidth, params.PaperHeight = size.Width, size.Height
	}
	if options.PreferCSSPageSize {
		params.PreferCSSPageSize = new(true)
	}
	params.PageRanges = options.PageRanges
	if options.GenerateDocumentOutline {
		// Chrome builds the outline from the tagged structure tree, so
		// asking for bookmarks without tagging silently produces none.
		params.GenerateDocumentOutline = new(true)
		params.GenerateTaggedPDF = new(true)
	} else if options.GenerateTaggedPDF {
		params.GenerateTaggedPDF = new(true)
	}

	if options.HeaderTemplate != "" || options.FooterTemplate != "" {
		// Chrome renders nothing for an empty template, but it also
		// substitutes its own default when the string is empty, so send a
		// blank element for the side the caller left out.
		header, footer := options.HeaderTemplate, options.FooterTemplate
		if header == "" {
			header = "<span></span>"
		}
		if footer == "" {
			footer = "<span></span>"
		}
		params.DisplayHeaderFooter = new(true)
		params.HeaderTemplate, params.FooterTemplate = header, footer
	}

	res, err := chromedp.Call(p.ctx, page.PrintToPDF, params)
	if err != nil {
		return nil, fmt.Errorf("generating PDF: %w", err)
	}
	return res.Data, nil
}

// GetText gets text content of an element
func (p *Page) GetText(selector string) (string, error) {
	text, err := chromedp.Run(p.ctx, chromedp.Text(chromedp.CSS(selector), chromedp.NodeVisible))
	if err != nil {
		return "", fmt.Errorf(fmt.Sprintf("getting text from %s", selector)+": %w", err)
	}
	return text, nil
}

// GetAttribute gets an attribute value
func (p *Page) GetAttribute(selector, attribute string) (string, error) {
	expr := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) throw new Error("element not found: " + %s);
		const name = %s;
		if (name === "value" && "value" in el) return el.value;
		return el.getAttribute(name) || "";
	})()`, jsString(selector), jsString(selector), jsString(attribute))
	if err := chromedp.Do(p.ctx, chromedp.WaitReady(selector)); err != nil {
		return "", fmt.Errorf(fmt.Sprintf("getting attribute %s from %s", attribute, selector)+": %w", err)
	}
	return chromedp.Run(p.ctx, chromedp.Evaluate[string](expr))
}

// SetViewport sets the viewport size
func (p *Page) SetViewport(width, height int) error {
	return chromedp.Do(p.ctx,
		chromedp.EmulateViewport(int64(width), int64(height)),
	)
}

// Focus focuses an element
func (p *Page) Focus(selector string) error {
	return chromedp.Do(p.ctx,
		chromedp.WaitVisible(selector),
		chromedp.Focus(selector),
	)
}

// Hover hovers over an element
func (p *Page) Hover(selector string) error {
	// Get element position first
	nodes, err := chromedp.Run(p.ctx, chromedp.Nodes(selector, chromedp.NodeVisible))
	if err != nil {
		return err
	}

	if len(nodes) == 0 {
		return fmt.Errorf("element not found: %s", selector)
	}

	// Get box model to find element center
	box, err := p.getElementBox(nodes[0].NodeID)
	if err != nil {
		return err
	}

	// Move mouse to element center
	centerX := box.Content[0] + (box.Content[4]-box.Content[0])/2
	centerY := box.Content[1] + (box.Content[5]-box.Content[1])/2

	return chromedp.Do(p.ctx,
		chromedp.MouseEvent(chromedp.MouseMoved, centerX, centerY),
	)
}

// getElementBox gets the box model for an element
func (p *Page) getElementBox(nodeID cdp.NodeID) (*dom.BoxModel, error) {
	res, err := chromedp.Call(p.ctx, dom.GetBoxModel, dom.GetBoxModelParams{NodeID: nodeID})
	return res.Model, err
}

// SelectOption selects options in a select element
func (p *Page) SelectOption(selector string, values ...string) error {
	return chromedp.Do(p.ctx,
		chromedp.WaitVisible(selector),
		chromedp.SetAttributeValue(selector, "value", values[0]),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(
			`document.querySelector('%s').dispatchEvent(new Event('change', {bubbles: true}))`,
			selector,
		)),
	)
}

// Press presses a key
func (p *Page) Press(key string) error {
	return chromedp.Do(p.ctx,
		chromedp.KeyEvent(key),
	)
}

// ElementExists checks if an element exists
func (p *Page) ElementExists(selector string) (bool, error) {
	nodes, err := chromedp.Run(p.ctx, chromedp.Nodes(selector))
	if err != nil {
		return false, nil // Element doesn't exist
	}
	return len(nodes) > 0, nil
}

// ElementVisible checks if an element is visible
func (p *Page) ElementVisible(selector string) (bool, error) {
	visible, err := chromedp.Run(p.ctx,
		chromedp.Evaluate[bool](fmt.Sprintf(`
			(() => {
				const el = document.querySelector('%s');
				if (!el) return false;
				const style = window.getComputedStyle(el);
				return style.display !== 'none' && style.visibility !== 'hidden' && style.opacity !== '0';
			})()
		`, selector)),
	)
	if err != nil {
		return false, fmt.Errorf("checking visibility: %w", err)
	}
	return visible, nil
}

// WaitForFunction waits for a JavaScript function to return true
func (p *Page) WaitForFunction(expression string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(p.ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return errors.New("timeout waiting for function")
		case <-ticker.C:
			result, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expression))
			if err == nil && result {
				return nil
			}
		}
	}
}

// LoadState represents different page load states
type LoadState string

const (
	LoadStateLoad             LoadState = "load"
	LoadStateDOMContentLoaded LoadState = "domcontentloaded"
	LoadStateNetworkIdle      LoadState = "networkidle"
	LoadStateNetworkIdle0     LoadState = "networkidle0" // No network requests for 500ms
	LoadStateNetworkIdle2     LoadState = "networkidle2" // At most 2 network requests for 500ms
)

// WaitForLoadState waits for a specific load state
func (p *Page) WaitForLoadState(ctx context.Context, state LoadState) error {
	switch state {
	case LoadStateDOMContentLoaded:
		return chromedp.Do(ctx, chromedp.WaitReady("body"))

	case LoadStateNetworkIdle, LoadStateNetworkIdle0:
		config := DefaultStabilityConfig()
		config.NetworkIdleThreshold = 0
		config.DOMStableThreshold = -1 // Disable DOM check for network idle
		config.WaitForImages = false
		config.WaitForFonts = false
		config.WaitForStylesheets = false
		config.WaitForScripts = false
		config.WaitForAnimationFrame = false
		config.WaitForIdleCallback = false

		detector := NewStabilityDetector(p, config)
		return detector.WaitForStability(ctx)

	case LoadStateNetworkIdle2:
		config := DefaultStabilityConfig()
		config.NetworkIdleThreshold = 2
		config.DOMStableThreshold = -1 // Disable DOM check for network idle
		config.WaitForImages = false
		config.WaitForFonts = false
		config.WaitForStylesheets = false
		config.WaitForScripts = false
		config.WaitForAnimationFrame = false
		config.WaitForIdleCallback = false

		detector := NewStabilityDetector(p, config)
		return detector.WaitForStability(ctx)

	default: // LoadStateLoad
		// Default chromedp behavior - waits for load event
		return nil
	}
}

// WaitForStability waits for the page to reach a stable state using custom configuration
func (p *Page) WaitForStability(ctx context.Context, config *StabilityConfig) error {
	if p.stabilityDetector == nil {
		p.stabilityDetector = NewStabilityDetector(p, config)
	}

	return p.stabilityDetector.WaitForStability(ctx)
}

// ConfigureStability configures stability detection options
func (p *Page) ConfigureStability(opts ...StabilityOption) {
	config := DefaultStabilityConfig()
	for _, opt := range opts {
		opt(config)
	}

	p.stabilityDetector = NewStabilityDetector(p, config)
}

// GetStabilityMetrics returns current stability metrics
func (p *Page) GetStabilityMetrics() *StabilityMetrics {
	if p.stabilityDetector == nil {
		return nil
	}

	metrics := p.stabilityDetector.GetMetrics()
	return &metrics
}

// EnableWebSocketMonitoring enables WebSocket monitoring on this page
func (p *Page) EnableWebSocketMonitoring() error {
	if p.webSocketMonitor == nil {
		p.webSocketMonitor = NewWebSocketMonitor(p)
	}
	return p.webSocketMonitor.Enable()
}

// DisableWebSocketMonitoring disables WebSocket monitoring on this page
func (p *Page) DisableWebSocketMonitoring() error {
	if p.webSocketMonitor == nil {
		return nil
	}
	return p.webSocketMonitor.Disable()
}

// GetWebSocketConnections returns all WebSocket connections on this page
func (p *Page) GetWebSocketConnections() map[string]*WebSocketConnection {
	if p.webSocketMonitor == nil {
		return make(map[string]*WebSocketConnection)
	}
	return p.webSocketMonitor.GetConnections()
}

// GetWebSocketConnection returns a specific WebSocket connection by ID
func (p *Page) GetWebSocketConnection(id string) (*WebSocketConnection, bool) {
	if p.webSocketMonitor == nil {
		return nil, false
	}
	return p.webSocketMonitor.GetConnection(id)
}

// WaitForWebSocketConnection waits for a WebSocket connection to a specific URL
func (p *Page) WaitForWebSocketConnection(urlPattern string, timeout time.Duration) (*WebSocketConnection, error) {
	if p.webSocketMonitor == nil {
		if err := p.EnableWebSocketMonitoring(); err != nil {
			return nil, err
		}
	}
	return p.webSocketMonitor.WaitForConnection(urlPattern, timeout)
}

// SendWebSocketMessage sends a message through a WebSocket connection
func (p *Page) SendWebSocketMessage(connectionID string, message interface{}) error {
	if p.webSocketMonitor == nil {
		return errors.New("WebSocket monitoring not enabled")
	}
	return p.webSocketMonitor.SendMessage(connectionID, message)
}

// GetWebSocketStats returns statistics for all WebSocket connections
func (p *Page) GetWebSocketStats() map[string]interface{} {
	if p.webSocketMonitor == nil {
		return make(map[string]interface{})
	}
	return p.webSocketMonitor.GetStats()
}

// SetWebSocketFrameHandler sets a callback for WebSocket frames
func (p *Page) SetWebSocketFrameHandler(
	onFrameReceived func(*WebSocketConnection, *WebSocketFrame),
	onFrameSent func(*WebSocketConnection, *WebSocketFrame),
) {
	if p.webSocketMonitor == nil {
		p.webSocketMonitor = NewWebSocketMonitor(p)
	}
	p.webSocketMonitor.SetOnFrameReceived(onFrameReceived)
	p.webSocketMonitor.SetOnFrameSent(onFrameSent)
}

// SetWebSocketConnectionHandler sets callbacks for WebSocket connection events
func (p *Page) SetWebSocketConnectionHandler(
	onConnect func(*WebSocketConnection),
	onDisconnect func(*WebSocketConnection),
	onError func(*WebSocketConnection, error),
) {
	if p.webSocketMonitor == nil {
		p.webSocketMonitor = NewWebSocketMonitor(p)
	}
	p.webSocketMonitor.SetOnConnect(onConnect)
	p.webSocketMonitor.SetOnDisconnect(onDisconnect)
	p.webSocketMonitor.SetOnError(onError)
}

// ClickByRole clicks an element by its ARIA role and accessible name.
// If nth > 0, it clicks the nth matching element (0-indexed).
func (p *Page) ClickByRole(role, name string, nth int, opts ...ClickOption) error {
	options := &ClickOptions{
		Button:  "left",
		Count:   1,
		Delay:   0,
		Timeout: 30 * time.Second,
	}

	for _, opt := range opts {
		opt(options)
	}

	ctx, cancel := context.WithTimeout(p.ctx, options.Timeout)
	defer cancel()

	// Build JavaScript to find and click element by role
	js := fmt.Sprintf(`
(function() {
	const role = %q;
	const name = %q;
	const nth = %d;

	function getImplicitRole(el) {
		const tag = el.tagName.toLowerCase();
		const type = el.getAttribute('type');
		switch (tag) {
			case 'button': return 'button';
			case 'a': return el.hasAttribute('href') ? 'link' : null;
			case 'input':
				switch (type) {
					case 'button':
					case 'submit':
					case 'reset': return 'button';
					case 'checkbox': return 'checkbox';
					case 'radio': return 'radio';
					case 'range': return 'slider';
					case 'search': return 'searchbox';
					default: return 'textbox';
				}
			case 'textarea': return 'textbox';
			case 'select': return el.hasAttribute('multiple') ? 'listbox' : 'combobox';
			case 'h1': case 'h2': case 'h3': case 'h4': case 'h5': case 'h6': return 'heading';
			default: return null;
		}
	}

	function getAccessibleName(el) {
		if (el.getAttribute('aria-label')) return el.getAttribute('aria-label');
		if (el.id) {
			const label = document.querySelector('label[for="' + el.id + '"]');
			if (label) return label.textContent.trim();
		}
		const tag = el.tagName.toLowerCase();
		if (tag === 'button' || tag === 'a') return el.textContent.trim();
		if (tag === 'input' || tag === 'textarea') return el.placeholder || '';
		if (tag === 'img') return el.alt || '';
		return el.title || '';
	}

	const allElements = document.querySelectorAll('*');
	const matches = [];

	for (const el of allElements) {
		const elRole = el.getAttribute('role') || getImplicitRole(el);
		if (elRole !== role) continue;

		const elName = getAccessibleName(el);
		if (name && elName !== name) continue;

		matches.push(el);
	}

	if (matches.length === 0) {
		throw new Error('No element found with role "' + role + '"' + (name ? ' and name "' + name + '"' : ''));
	}

	const index = Math.min(nth, matches.length - 1);
	const target = matches[index];

	// Scroll into view and click
	target.scrollIntoView({ behavior: 'instant', block: 'center' });
	target.click();
	return true;
})()
`, role, name, nth)

	_, err := chromedp.Run(ctx, chromedp.Evaluate[bool](js))
	if err != nil {
		return fmt.Errorf(fmt.Sprintf("clicking element with role=%s name=%q nth=%d", role, name, nth)+": %w", err)
	}

	return nil
}

// TypeByRole types text into an element by its ARIA role and accessible name.
// If nth > 0, it types into the nth matching element (0-indexed).
func (p *Page) TypeByRole(role, name, text string, nth int, opts ...TypeOption) error {
	options := &TypeOptions{
		Delay:   0,
		Timeout: 30 * time.Second,
	}

	for _, opt := range opts {
		opt(options)
	}

	ctx, cancel := context.WithTimeout(p.ctx, options.Timeout)
	defer cancel()

	// Build JavaScript to find element by role and focus it
	js := fmt.Sprintf(`
(function() {
	const role = %q;
	const name = %q;
	const nth = %d;

	function getImplicitRole(el) {
		const tag = el.tagName.toLowerCase();
		const type = el.getAttribute('type');
		switch (tag) {
			case 'button': return 'button';
			case 'a': return el.hasAttribute('href') ? 'link' : null;
			case 'input':
				switch (type) {
					case 'button':
					case 'submit':
					case 'reset': return 'button';
					case 'checkbox': return 'checkbox';
					case 'radio': return 'radio';
					case 'range': return 'slider';
					case 'search': return 'searchbox';
					default: return 'textbox';
				}
			case 'textarea': return 'textbox';
			case 'select': return el.hasAttribute('multiple') ? 'listbox' : 'combobox';
			default: return null;
		}
	}

	function getAccessibleName(el) {
		if (el.getAttribute('aria-label')) return el.getAttribute('aria-label');
		if (el.id) {
			const label = document.querySelector('label[for="' + el.id + '"]');
			if (label) return label.textContent.trim();
		}
		const tag = el.tagName.toLowerCase();
		if (tag === 'input' || tag === 'textarea') return el.placeholder || '';
		return el.title || '';
	}

	const allElements = document.querySelectorAll('*');
	const matches = [];

	for (const el of allElements) {
		const elRole = el.getAttribute('role') || getImplicitRole(el);
		if (elRole !== role) continue;

		const elName = getAccessibleName(el);
		if (name && elName !== name) continue;

		matches.push(el);
	}

	if (matches.length === 0) {
		throw new Error('No element found with role "' + role + '"' + (name ? ' and name "' + name + '"' : ''));
	}

	const index = Math.min(nth, matches.length - 1);
	const target = matches[index];

	// Return a unique selector for this element
	target.scrollIntoView({ behavior: 'instant', block: 'center' });
	target.focus();

	// Generate a unique ID if needed
	if (!target.id) {
		target.id = '__cdp_ref_' + Date.now() + '_' + Math.random().toString(36).substr(2, 9);
	}
	return '#' + target.id;
})()
`, role, name, nth)

	selector, err := chromedp.Run(ctx, chromedp.Evaluate[string](js))
	if err != nil {
		return fmt.Errorf(fmt.Sprintf("finding element with role=%s name=%q nth=%d", role, name, nth)+": %w", err)
	}

	// Clear the field, then type.
	if err := chromedp.Do(ctx,
		chromedp.Clear(selector),
		chromedp.SendKeys(selector, text),
	); err != nil {
		return fmt.Errorf(fmt.Sprintf("typing into element with role=%s name=%q", role, name)+": %w", err)
	}

	return nil
}

// FillByRole is an alias for TypeByRole.
func (p *Page) FillByRole(role, name, text string, nth int, opts ...TypeOption) error {
	return p.TypeByRole(role, name, text, nth, opts...)
}
