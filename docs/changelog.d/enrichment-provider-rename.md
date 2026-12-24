### Bug fixes

- Renaming a person enrichment provider in `config.toml` no longer stops the daemon from starting. The renamed provider keeps the consent you already gave. If you saved its API key in Settings, save the key again under the new name. A key supplied through `api_key_env` keeps working.
