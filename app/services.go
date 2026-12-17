package app

// Service Configuration is the framework's admin package's page (its docs/
// service-configuration.md): the listeners' settings are the rows of its
// DdServiceSetting, which every node opens the listeners with. Every page
// that kept settings of its own here (Payment Checkout, the Sales Agent, DNS,
// Google, sign-in) is a package's now (H4 of the framework's
// app-features-as-yaml.md); the handler only moves an older app's rows into
// the packages' records (settingsmove.go).

const servicesPath = "/admin/services"

// settingsClassName is the admin package's class of the listeners'
// settings, one row per listener and setting (settings_rows).
const settingsClassName = "DdServiceSetting"
