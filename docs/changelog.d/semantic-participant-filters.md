### Bug fixes

- Semantic and hybrid search now return only the chosen sender's messages when you filter by sender name over HTTP. The filters `to:`, `cc:`, `bcc:`, and their `-` forms match complete email addresses exactly. Other email text matches part of an address. Phone numbers must match as stored, as in `renewal -to:+12025550101`. HTTP keyword search now returns an error for `sender_name` instead of ignoring it.
