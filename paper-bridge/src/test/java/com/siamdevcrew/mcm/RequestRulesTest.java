package com.siamdevcrew.mcm;
import com.google.gson.JsonParser;
import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;
final class RequestRulesTest {
    @Test void acceptsBoundedItem() { assertDoesNotThrow(()->RequestRules.item(JsonParser.parseString("{\"material\":\"STONE\",\"amount\":1,\"display_name\":\"Test\",\"lore\":[\"One\"]}").getAsJsonObject())); }
    @Test void rejectsInvalidRequests() {
        for(String s:new String[]{"{}","{\"material\":\"STONE\",\"amount\":1.5}","{\"material\":\"STONE\",\"amount\":\"1\"}","{\"material\":\"STONE\",\"amount\":-1}","{\"material\":\"STONE\",\"amount\":1,\"command\":\"op player\"}","{\"material\":\"STONE\",\"amount\":1,\"lore\":[{}]}","{\"material\":\"STONE\",\"amount\":1,\"display_name\":null}"}) assertThrows(IllegalArgumentException.class,()->RequestRules.item(JsonParser.parseString(s).getAsJsonObject()),s);
    }
    @Test void acceptsRankChanges() {
        assertArrayEquals(new String[]{"vip","set","Notch"},RequestRules.rank(JsonParser.parseString("{\"group\":\"vip\",\"action\":\"set\",\"name\":\"Notch\"}").getAsJsonObject()));
        assertArrayEquals(new String[]{"mvp-2","remove",null},RequestRules.rank(JsonParser.parseString("{\"group\":\"mvp-2\",\"action\":\"remove\"}").getAsJsonObject()));
    }
    @Test void rejectsInvalidRankChanges() {
        for(String s:new String[]{"{}","{\"group\":\"VIP\",\"action\":\"set\"}","{\"group\":\"vip; op me\",\"action\":\"set\"}","{\"group\":\"vip\",\"action\":\"permission\"}","{\"group\":\"vip\",\"action\":\"set\",\"command\":\"op\"}","{\"group\":\"vip\",\"action\":\"set\",\"name\":\"a b\"}","{\"group\":1,\"action\":\"set\"}"}) assertThrows(IllegalArgumentException.class,()->RequestRules.rank(JsonParser.parseString(s).getAsJsonObject()),s);
    }
    @Test void readsWithin() {
        assertEquals(java.util.List.of("member","vip"),RequestRules.within(JsonParser.parseString("{\"group\":\"vip\",\"action\":\"set\",\"within\":[\"member\",\"vip\"]}").getAsJsonObject()));
        assertEquals(java.util.List.of(),RequestRules.within(JsonParser.parseString("{\"group\":\"vip\",\"action\":\"set\"}").getAsJsonObject()));
        for(String s:new String[]{"{\"within\":\"vip\"}","{\"within\":[\"VIP\"]}","{\"within\":[1]}"}) assertThrows(IllegalArgumentException.class,()->RequestRules.within(JsonParser.parseString(s).getAsJsonObject()),s);
    }
}
