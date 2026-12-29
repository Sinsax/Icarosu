package kernel

import (
	"context"
	"fmt"
	"sort"
	"time"

	"icarosu/internal/sdk"
)

type pluginRecord struct {
	plugin    sdk.Plugin
	health    sdk.Health
	running   bool
	startedAt time.Time
	lastError string
}

type registry struct {
	records map[string]*pluginRecord
	order   []string
}

func newRegistry() *registry {
	return &registry{records: make(map[string]*pluginRecord)}
}

func (r *registry) register(p sdk.Plugin) (err error) {
	if p == nil {
		return fmt.Errorf("plugin is nil")
	}
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("plugin ID panic: %v", rec)
		}
	}()
	id := p.ID()
	if id == "" {
		return fmt.Errorf("plugin id is empty")
	}
	if _, ok := r.records[id]; ok {
		return fmt.Errorf("duplicate plugin id %q", id)
	}
	r.records[id] = &pluginRecord{plugin: p, health: sdk.Healthy()}
	r.order = append(r.order, id)
	return nil
}

// sorted 返回按 ID 排序的注册快照，保证启动/健康遍历确定性。
func (r *registry) sorted() []string {
	ids := append([]string(nil), r.order...)
	sort.Strings(ids)
	return ids
}

func (r *registry) get(id string) *pluginRecord { return r.records[id] }

func singletonConflicts(records map[string]*pluginRecord, order []string) error {
	deciders := make(map[string]string)
	renderers := make(map[string]string)
	responders := make(map[string]string)
	selectors := make(map[string]string)
	workingSets := make(map[string]string)
	emotions := make(map[string]string)
	learnings := make(map[string]string)
	for _, id := range order {
		p := records[id].plugin
		if _, ok := p.(sdk.Decider); ok {
			if prev, dup := deciders[""]; dup {
				return fmt.Errorf("multiple deciders: %q and %q", prev, id)
			}
			deciders[""] = id
		}
		if _, ok := p.(sdk.Renderer); ok {
			if prev, dup := renderers[""]; dup {
				return fmt.Errorf("multiple renderers: %q and %q", prev, id)
			}
			renderers[""] = id
		}
		if _, ok := p.(sdk.Responder); ok {
			if prev, dup := responders[""]; dup {
				return fmt.Errorf("multiple responders: %q and %q", prev, id)
			}
			responders[""] = id
		}
		if _, ok := p.(sdk.ToolSelector); ok {
			if prev, dup := selectors[""]; dup {
				return fmt.Errorf("multiple tool selectors: %q and %q", prev, id)
			}
			selectors[""] = id
		}
		if _, ok := p.(sdk.WorkingSetProvider); ok {
			if prev, dup := workingSets[""]; dup {
				return fmt.Errorf("multiple working set providers: %q and %q", prev, id)
			}
			workingSets[""] = id
		}
		if _, ok := p.(sdk.EmotionProvider); ok {
			if prev, dup := emotions[""]; dup {
				return fmt.Errorf("multiple emotion providers: %q and %q", prev, id)
			}
			emotions[""] = id
		}
		if _, ok := p.(sdk.LearningProvider); ok {
			if prev, dup := learnings[""]; dup {
				return fmt.Errorf("multiple learning providers: %q and %q", prev, id)
			}
			learnings[""] = id
		}
	}
	return nil
}

func pluginName(p sdk.Plugin) string {
	type namer interface{ Name() string }
	if n, ok := p.(namer); ok {
		if name := n.Name(); name != "" {
			return name
		}
	}
	return p.ID()
}

func (k *Kernel) callStart(ctx context.Context, p sdk.Plugin) (err error) {
	s, ok := p.(sdk.Starter)
	if !ok {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = &sdk.Error{Code: sdk.ErrPluginPanic, Message: fmt.Sprintf("start panic: %v", r)}
		}
	}()
	return s.Start(ctx)
}

func (k *Kernel) callStop(ctx context.Context, p sdk.Plugin) (err error) {
	s, ok := p.(sdk.Stopper)
	if !ok {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = &sdk.Error{Code: sdk.ErrPluginPanic, Message: fmt.Sprintf("stop panic: %v", r)}
		}
	}()
	return s.Stop(ctx)
}

func (k *Kernel) callHealth(ctx context.Context, p sdk.Plugin) (h sdk.Health) {
	defer func() {
		if r := recover(); r != nil {
			h = sdk.Failed(fmt.Sprintf("health panic: %v", r))
		}
	}()
	if hc, ok := p.(sdk.HealthChecker); ok {
		h = hc.Health(ctx)
	} else {
		h = sdk.Healthy()
	}
	if h.CheckedAt.IsZero() {
		h.CheckedAt = k.opts.Clock.Now()
	}
	if h.Status == "" {
		h.Status = sdk.HealthOK
	}
	return h
}
