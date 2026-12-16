### Bug fixes

- WhatsApp Android imports now skip and report otherwise eligible messages
  whose IDs appear in multiple chats in the same backup. Hidden chats count
  when checking for shared IDs. This prevents a reimport from moving an
  archived message to another chat.
