package com.siamdevcrew.mcm;

import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import net.kyori.adventure.text.Component;
import net.kyori.adventure.text.serializer.plain.PlainTextComponentSerializer;
import org.bukkit.Bukkit;
import org.bukkit.Material;
import org.bukkit.entity.Item;
import org.bukkit.World;
import org.bukkit.entity.Player;
import org.bukkit.inventory.ItemStack;
import org.bukkit.inventory.meta.ItemMeta;
import org.bukkit.plugin.java.JavaPlugin;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.time.Instant;
import java.util.*;
import java.util.concurrent.*;
import java.util.function.Supplier;

/** Bukkit access happens exclusively on the server thread. HTTP never executes commands. */
public final class BridgePlugin extends JavaPlugin implements org.bukkit.event.Listener {
    private final Gson gson = new Gson();
    private HttpServer server;
    private ThreadPoolExecutor workers;
    private SnapshotStore snapshots;
    private byte[] authorization;

    @Override public void onEnable() {
        String token = System.getenv("MCM_PAPER_TOKEN");
        if (token == null || token.length() < 32) {
            getLogger().severe("MCM_PAPER_TOKEN of at least 32 characters is required; bridge disabled");
            getServer().getPluginManager().disablePlugin(this);
            return;
        }
        authorization = ("Bearer " + token).getBytes(StandardCharsets.UTF_8);
        try {
            server = HttpServer.create(new InetSocketAddress("127.0.0.1", 9082), 16);
            workers = new ThreadPoolExecutor(2, 4, 30, TimeUnit.SECONDS, new ArrayBlockingQueue<>(16), new ThreadPoolExecutor.AbortPolicy());
            server.setExecutor(workers);
            server.createContext("/v1/", this::handle);
            server.start();
        } catch (IOException e) {
            getLogger().severe("Cannot bind local bridge: " + e.getMessage());
            getServer().getPluginManager().disablePlugin(this);
            return;
        }
        // Offline inventory: snapshots on quit, every 5 minutes for online players, and on disable.
        try {
            snapshots = new SnapshotStore(getDataFolder().toPath().resolve("snapshots"), getLogger());
            Bukkit.getScheduler().runTaskAsynchronously(this, () -> {
                try { int n = snapshots.prune(java.time.Duration.ofDays(180), Instant.now()); if (n > 0) getLogger().info("Removed " + n + " inventory snapshots older than 180 days"); }
                catch (IOException e) { getLogger().warning("Snapshot prune failed: " + e.getMessage()); }
            });
            getServer().getPluginManager().registerEvents(this, this);
            Bukkit.getScheduler().runTaskTimer(this, () -> { for (Player p : Bukkit.getOnlinePlayers()) snapshots.save(p.getUniqueId(), snapshot(p)); }, 6000L, 6000L);
        } catch (IOException e) {
            getLogger().warning("Offline inventory snapshots disabled: " + e.getMessage());
        }
    }
    @org.bukkit.event.EventHandler(priority = org.bukkit.event.EventPriority.MONITOR)
    public void onQuit(org.bukkit.event.player.PlayerQuitEvent event) {
        if (snapshots != null) snapshots.save(event.getPlayer().getUniqueId(), snapshot(event.getPlayer()));
    }
    @Override public void onDisable() {
        if (server != null) server.stop(0);
        if (workers != null) workers.shutdownNow();
        if (snapshots != null) {
            snapshots.close();
            for (Player p : Bukkit.getOnlinePlayers()) snapshots.write(p.getUniqueId(), snapshot(p));
        }
    }
    private void send(HttpExchange exchange, int status, Object value) throws IOException {
        byte[] bytes = gson.toJson(value).getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type", "application/json");
        exchange.getResponseHeaders().set("Cache-Control", "no-store");
        exchange.sendResponseHeaders(status, bytes.length);
        exchange.getResponseBody().write(bytes);
    }
    private void handle(HttpExchange exchange) throws IOException {
        try {
            String header = exchange.getRequestHeaders().getFirst("Authorization");
            if (header == null || !MessageDigest.isEqual(authorization, header.getBytes(StandardCharsets.UTF_8))) {
                send(exchange, 401, Map.of("error", "unauthorized")); return;
            }
            String path = exchange.getRequestURI().getPath();
            String method = exchange.getRequestMethod();
            if (method.equals("GET") && path.equals("/v1/players")) {
                send(exchange, 200, onMain(() -> Bukkit.getOnlinePlayers().stream().map(p -> Map.of("uuid", p.getUniqueId().toString(), "name", p.getName())).toList()));
            } else if (method.equals("GET") && path.equals("/v1/health")) {
                send(exchange, 200, onMain(this::health));
            } else if (method.equals("GET") && path.equals("/v1/resources")) {
                send(exchange, 200, onMain(this::resources));
            } else if (method.equals("GET") && path.equals("/v1/groups")) {
                send(exchange, 200, Map.of("groups", ranks().groups()));
            } else if (path.matches("/v1/players/[^/]+/groups")) {
                UUID uuid = UUID.fromString(path.split("/")[3]);
                if (method.equals("GET")) send(exchange, 200, ranks().player(uuid));
                else if (method.equals("POST")) {
                    byte[] body = exchange.getRequestBody().readNBytes(4097);
                    if (body.length > 4096) throw new Failure(413, "request exceeds 4 KiB");
                    JsonObject input = JsonParser.parseString(new String(body, StandardCharsets.UTF_8)).getAsJsonObject();
                    String[] change = RequestRules.rank(input);
                    send(exchange, 200, ranks().change(uuid, change[2], change[0], change[1], RequestRules.within(input)));
                } else throw new Failure(405, "method not allowed");
            } else {
                String[] parts = path.split("/");
                if (parts.length < 5 || !parts[1].equals("v1") || !parts[2].equals("players") || !parts[4].equals("inventory")) throw new Failure(404, "route not found");
                UUID uuid = UUID.fromString(parts[3]);
                if (method.equals("GET") && parts.length == 5) {
                    // Online: live. Offline: the newest snapshot (read-only), or 404 no_snapshot.
                    Map<String,Object> live = onMain(() -> { Player p = Bukkit.getPlayer(uuid); return p == null ? null : inventory(p); });
                    if (live != null) { send(exchange, 200, live); return; }
                    JsonObject snap = snapshots == null ? null : snapshots.read(uuid);
                    if (snap == null) throw new Failure(404, "no inventory snapshot for this player yet; it is taken when they next leave the game", "no_snapshot");
                    send(exchange, 200, snap);
                } else if (method.equals("PUT") && parts.length == 6) {
                    int slot = Integer.parseInt(parts[5]);
                    if (slot < 0 || slot > 40) throw new Failure(400, "slot must be 0..40");
                    byte[] body = exchange.getRequestBody().readNBytes(16385);
                    if (body.length > 16384) throw new Failure(413, "request exceeds 16 KiB");
                    JsonObject input = JsonParser.parseString(new String(body, StandardCharsets.UTF_8)).getAsJsonObject();
                    RequestRules.item(input);
                    String expected = exchange.getRequestHeaders().getFirst("If-Match");
                    send(exchange, 200, onMain(() -> replace(player(uuid), slot, expected, input)));
                } else throw new Failure(405, "method not allowed");
            }
        } catch (Failure e) { send(exchange, e.status, e.code == null ? Map.of("error", e.getMessage()) : Map.of("error", e.getMessage(), "code", e.code)); }
        catch (RankService.Refused e) { send(exchange, e.status, Map.of("error", e.getMessage())); }
        catch (java.util.concurrent.TimeoutException e) { send(exchange, 503, Map.of("error", "LuckPerms did not answer in time; inspect the rank before retrying")); }
        catch (IllegalArgumentException | IllegalStateException | com.google.gson.JsonParseException e) { send(exchange, 400, Map.of("error", "invalid request")); }
        catch (Exception e) { getLogger().warning("Bridge request failed: " + e.getClass().getSimpleName()); send(exchange, 503, Map.of("error", "bridge unavailable; inspect state before retry")); }
        finally { exchange.close(); }
    }
    private <T> T onMain(Supplier<T> action) throws Exception {
        CompletableFuture<T> result = new CompletableFuture<>();
        var task = Bukkit.getScheduler().runTask(this, () -> {
            if (result.isCancelled()) return;
            try { result.complete(action.get()); } catch (Throwable e) { result.completeExceptionally(e); }
        });
        try { return result.get(3, TimeUnit.SECONDS); }
        catch (TimeoutException e) { result.cancel(false); task.cancel(); throw new Failure(503, "server tick timeout; inspect state before retry"); }
        catch (ExecutionException e) { if (e.getCause() instanceof Failure f) throw f; if(e.getCause() instanceof IllegalArgumentException a) throw a; throw e; }
    }
    private volatile RankService ranks;
    /** LuckPerms ranks, loaded by name only when LuckPerms is enabled so the bridge never links its API otherwise. */
    private RankService ranks() throws Exception {
        if (!getServer().getPluginManager().isPluginEnabled("LuckPerms")) throw new Failure(409, "LuckPerms is not installed or not enabled on this server");
        RankService r = ranks;
        if (r == null) ranks = r = (RankService) Class.forName("com.siamdevcrew.mcm.LuckPermsRanks").getDeclaredConstructor().newInstance();
        return r;
    }
    private Player player(UUID id) { Player p=Bukkit.getPlayer(id); if(p==null)throw new Failure(404,"player must be online","offline");return p; }
    private String hash(ItemStack item) {
        try { byte[] bytes = item == null || item.getType().isAir() ? new byte[0] : item.serializeAsBytes();return HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(bytes)); }
        catch (Exception e) { throw new IllegalStateException(e); }
    }
    private Map<String,Object> describe(ItemStack item,int slot) { return describe(item,slot,true); }
    /** One slot: material, amount and, when set, display name, enchantments, stored enchantments
     *  (books), damage and lore. sha256 (the If-Match of a live edit) only where edits are allowed. */
    private Map<String,Object> describe(ItemStack item,int slot,boolean withHash) {
        Map<String,Object> out=new LinkedHashMap<>();out.put("slot",slot);if(withHash)out.put("sha256",hash(item));
        if(item==null||item.getType().isAir()){out.put("material","AIR");out.put("amount",0);return out;}
        out.put("material",item.getType().name());out.put("amount",item.getAmount());
        ItemMeta meta=item.getItemMeta();if(meta==null)return out;
        PlainTextComponentSerializer plain=PlainTextComponentSerializer.plainText();
        if(meta.hasDisplayName())out.put("display_name",plain.serialize(meta.displayName()));
        if(!meta.getEnchants().isEmpty())out.put("enchantments",enchants(meta.getEnchants()));
        if(meta instanceof org.bukkit.inventory.meta.EnchantmentStorageMeta book&&book.hasStoredEnchants())out.put("stored_enchantments",enchants(book.getStoredEnchants()));
        if(meta instanceof org.bukkit.inventory.meta.Damageable d&&item.getType().getMaxDurability()>0){out.put("damage",d.getDamage());out.put("max_damage",(int)item.getType().getMaxDurability());}
        if(meta.hasLore()&&meta.lore()!=null)out.put("lore",meta.lore().stream().map(plain::serialize).toList());
        return out;
    }
    private static Map<String,Integer> enchants(Map<org.bukkit.enchantments.Enchantment,Integer> in) {
        Map<String,Integer> out=new TreeMap<>();in.forEach((e,l)->out.put(e.getKey().getKey(),l));return out;
    }
    /** slots 0–40 (0–8 hotbar, 9–35 main, 36–39 armor boots→helmet, 40 offhand) and the ender chest (read-only). */
    private Map<String,Object> contents(Player player,boolean live) {
        List<Map<String,Object>> slots=new ArrayList<>();for(int i=0;i<player.getInventory().getSize();i++)slots.add(describe(player.getInventory().getItem(i),i,live));
        List<Map<String,Object>> ender=new ArrayList<>();for(int i=0;i<player.getEnderChest().getSize();i++)ender.add(describe(player.getEnderChest().getItem(i),i,false));
        Map<String,Object> out=new LinkedHashMap<>();
        out.put("uuid",player.getUniqueId().toString());out.put("name",player.getName());
        out.put("source",live?"live":"snapshot");out.put(live?"observed_at":"captured_at",Instant.now().toString());
        out.put("slots",slots);out.put("ender_chest",ender);
        return out;
    }
    private Map<String,Object> inventory(Player player) { return contents(player,true); }
    private Map<String,Object> snapshot(Player player) { return contents(player,false); }
    private Map<String,Object> replace(Player player,int slot,String expected,JsonObject input) {
        if(expected==null||!expected.equals("\""+hash(player.getInventory().getItem(slot))+"\""))throw new Failure(412,"slot changed; read inventory again");
        if(!input.has("material")||!input.has("amount"))throw new Failure(400,"material and amount required");
        Material material=Material.matchMaterial(input.get("material").getAsString());if(!input.get("amount").toString().matches("[0-9]{1,3}"))throw new Failure(400,"amount must be an integer");int amount=input.get("amount").getAsInt();
        if(material==null||(!material.isItem()&&!material.isAir())||amount<0||amount>material.getMaxStackSize()||material.isAir()&&amount!=0)throw new Failure(400,"invalid material or amount");
        ItemStack next=amount==0?null:new ItemStack(material,amount);
        if(next!=null){
            ItemMeta meta=next.getItemMeta();
            if(input.has("display_name")){String name=input.get("display_name").getAsString();if(name.length()>128)throw new Failure(400,"name too long");meta.displayName(Component.text(name));}
            if(input.has("lore")){var lines=input.getAsJsonArray("lore");if(lines.size()>16)throw new Failure(400,"too many lore lines");List<Component> lore=new ArrayList<>();for(var line:lines){String text=line.getAsString();if(text.length()>256)throw new Failure(400,"lore line too long");lore.add(Component.text(text));}meta.lore(lore);}
            next.setItemMeta(meta);
        }
        player.getInventory().setItem(slot,next);player.saveData();
        return describe(next,slot);
    }
    /** Server health: one short main-thread snapshot (TPS, tick times, players, heap, worlds). */
    private Map<String,Object> health() {
        Map<String,Object> out=new LinkedHashMap<>();
        double[] tps=Bukkit.getTPS();
        out.put("tps",List.of(round(tps[0]),round(tps[1]),round(tps[2])));
        long[] ticks=Bukkit.getTickTimes().clone();java.util.Arrays.sort(ticks);
        double p95=ticks.length==0?0:ticks[Math.min(ticks.length-1,(int)Math.ceil(ticks.length*0.95)-1)]/1e6, max=ticks.length==0?0:ticks[ticks.length-1]/1e6;
        out.put("mspt",Map.of("avg",round(Bukkit.getAverageTickTime()),"p95",round(p95),"max",round(max)));
        List<Map<String,Object>> players=new ArrayList<>();
        for(Player p:Bukkit.getOnlinePlayers())players.add(Map.of("uuid",p.getUniqueId().toString(),"name",p.getName(),"ping",p.getPing()));
        out.put("players",Map.of("online",players.size(),"max",Bukkit.getMaxPlayers(),"list",players));
        Runtime rt=Runtime.getRuntime();
        out.put("heap",Map.of("used",rt.totalMemory()-rt.freeMemory(),"committed",rt.totalMemory(),"max",rt.maxMemory()));
        List<Map<String,Object>> worlds=new ArrayList<>();
        for(World w:Bukkit.getWorlds())worlds.add(Map.of("name",w.getName(),"chunks",w.getLoadedChunks().length,"entities",w.getEntityCount(),"tile_entities",w.getTileEntityCount()));
        out.put("worlds",worlds);
        out.put("uptime_seconds",java.lang.management.ManagementFactory.getRuntimeMXBean().getUptime()/1000);
        out.put("version",Bukkit.getVersion());
        out.put("observed_at",Instant.now().toString());
        return out;
    }
    private static double round(double v){return Math.round(v*100)/100.0;}
    private Map<String,Object> resources() {
        // This is an explicitly bounded view of loaded entities and online inventories,
        // not an assertion about unloaded chunks, offline players or container contents.
        Map<String,Long> ground=new TreeMap<>(),players=new TreeMap<>();int seen=0;boolean truncated=false;
        outer: for(var world:Bukkit.getWorlds())for(var entity:world.getEntitiesByClass(Item.class)){
            if(++seen>10000){truncated=true;break outer;}ItemStack item=entity.getItemStack();ground.merge(item.getType().name(),(long)item.getAmount(),Long::sum);
        }
        int scanned=0;for(var player:Bukkit.getOnlinePlayers()){
            if(++scanned>1000){truncated=true;break;}
            for(ItemStack item:player.getInventory().getContents())if(item!=null&&!item.getType().isAir())players.merge(item.getType().name(),(long)item.getAmount(),Long::sum);
        }
        return Map.of("observed_at",Instant.now().toString(),"scope","loaded_ground_items_and_online_inventories","truncated",truncated,"ground",ground,"players",players);
    }
    private static final class Failure extends RuntimeException { final int status;final String code;Failure(int status,String message){this(status,message,null);}Failure(int status,String message,String code){super(message);this.status=status;this.code=code;} }
}
