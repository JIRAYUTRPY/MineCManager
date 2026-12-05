package com.siamdevcrew.mcm;
import com.google.gson.JsonObject;
import java.util.Set;
final class RequestRules {
    private RequestRules() {}
    static JsonObject item(JsonObject input) {
        if (!Set.of("material", "amount", "display_name", "lore").containsAll(input.keySet())) throw new IllegalArgumentException("unknown item field");
        if (!input.has("material") || !input.get("material").isJsonPrimitive() || !input.getAsJsonPrimitive("material").isString() || !input.get("material").getAsString().matches("[A-Z_]{1,80}")) throw new IllegalArgumentException("invalid material");
        if (!input.has("amount") || !input.get("amount").isJsonPrimitive() || !input.getAsJsonPrimitive("amount").isNumber() || !input.get("amount").toString().matches("[0-9]{1,3}")) throw new IllegalArgumentException("integer amount required");
        if (input.has("display_name") && (!input.get("display_name").isJsonPrimitive() || !input.getAsJsonPrimitive("display_name").isString() || input.get("display_name").getAsString().length()>128)) throw new IllegalArgumentException("invalid display_name");
        if (input.has("lore")) {
            if(!input.get("lore").isJsonArray() || input.getAsJsonArray("lore").size()>16) throw new IllegalArgumentException("invalid lore");
            for(var line:input.getAsJsonArray("lore")) if(!line.isJsonPrimitive()||!line.getAsJsonPrimitive().isString()||line.getAsString().length()>256) throw new IllegalArgumentException("invalid lore line");
        }
        return input;
    }
    /** A rank change: {group, action, name?, within?} → [group, action, name or null]. */
    static String[] rank(JsonObject input) {
        if (!Set.of("group", "action", "name", "within").containsAll(input.keySet())) throw new IllegalArgumentException("unknown rank field");
        String group = text(input, "group"), action = text(input, "action"), name = input.has("name") ? text(input, "name") : null;
        if (group == null || !group.matches("[a-z0-9_-]{1,36}")) throw new IllegalArgumentException("invalid group");
        if (!Set.of("set", "add", "remove").contains(action)) throw new IllegalArgumentException("invalid action");
        if (name != null && !name.matches("[A-Za-z0-9_]{3,16}")) throw new IllegalArgumentException("invalid name");
        return new String[] {group, action, name};
    }
    /** The optional "within" list of a set: group names (at most 64) whose membership set may replace. */
    static java.util.List<String> within(JsonObject input) {
        if (!input.has("within")) return java.util.List.of();
        if (!input.get("within").isJsonArray() || input.getAsJsonArray("within").size() > 64) throw new IllegalArgumentException("invalid within");
        java.util.List<String> out = new java.util.ArrayList<>();
        for (var e : input.getAsJsonArray("within")) {
            if (!e.isJsonPrimitive() || !e.getAsJsonPrimitive().isString() || !e.getAsString().matches("[a-z0-9_-]{1,36}")) throw new IllegalArgumentException("invalid within");
            out.add(e.getAsString());
        }
        return out;
    }
    private static String text(JsonObject input, String key) {
        if (!input.has(key) || !input.get(key).isJsonPrimitive() || !input.getAsJsonPrimitive(key).isString()) return null;
        return input.get(key).getAsString();
    }
}
