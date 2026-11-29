package backend

import confighttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/configs"

func (a *API) registerConfigRoutes() error {
	if err := confighttp.RegisterPlayer(a.Protect, a.store.Configs); err != nil {
		return err
	}
	return confighttp.RegisterOperator(a.operator, a.store.Configs, a.store.configPublication)
}
