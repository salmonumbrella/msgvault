### WeChat export import

`msgvault import-wechat <identifier> <export-path>` imports chat content from
WechatExporter TXT or HTML output. The importer keeps sender names, timestamps,
conversation names, and stable exporter message IDs when HTML includes them.
PDF files, backup databases, media, and generic call placeholders are not
imported. Call observations remain a separate future slice.
