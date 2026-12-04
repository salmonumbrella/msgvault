### WeChat export import

`msgvault import-wechat <identifier> <export-path>` imports chat content from
WechatExporter TXT or HTML output. The importer keeps sender names, timestamps,
conversation names, and stable exporter message IDs when HTML includes them.
PDF files, backup databases, and media are not imported. Call placeholders are
available separately through the read-only `wechat.ParseCallObservations` API.
