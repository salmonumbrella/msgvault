### Bug fixes

- Semantic and hybrid search now return only the chosen sender's messages when you filter by sender name over HTTP, and `to:`, `cc:`, `bcc:`, and their `-` forms now match phone numbers, such as `renewal -to:+12025550101`. HTTP keyword search now returns an error for `sender_name` instead of ignoring it.
