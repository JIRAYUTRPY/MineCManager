package com.siamdevcrew.mcm;

import java.util.ArrayList;
import java.util.Comparator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.TimeUnit;
import net.luckperms.api.LuckPerms;
import net.luckperms.api.LuckPermsProvider;
import net.luckperms.api.model.group.Group;
import net.luckperms.api.model.user.User;
import net.luckperms.api.node.NodeType;
import net.luckperms.api.node.types.InheritanceNode;

/**
 * Ranks through the LuckPerms API: reads and writes go to LuckPerms storage directly, so they work for
 * offline players and every change is read back (RCON cannot carry LuckPerms' asynchronous replies).
 * Only parent groups in the global context are managed; contextual and temporary groups are left alone.
 */
final class LuckPermsRanks implements RankService {
    private static final long WAIT = 10;
    private final LuckPerms luckPerms = LuckPermsProvider.get();

    private static <T> T await(CompletableFuture<T> future) throws Exception {
        return future.get(WAIT, TimeUnit.SECONDS);
    }

    @Override public List<Map<String, Object>> groups() throws Exception {
        await(luckPerms.getGroupManager().loadAllGroups());
        List<Map<String, Object>> out = new ArrayList<>();
        luckPerms.getGroupManager().getLoadedGroups().stream()
            .sorted(Comparator.comparingInt((Group g) -> -g.getWeight().orElse(0)).thenComparing(Group::getName))
            .forEach(g -> {
                Map<String, Object> m = new LinkedHashMap<>();
                m.put("name", g.getName());
                m.put("display_name", g.getDisplayName() == null ? g.getName() : g.getDisplayName());
                m.put("weight", g.getWeight().orElse(0));
                out.add(m);
            });
        return out;
    }

    private static boolean managed(InheritanceNode node) {
        return node.getContexts().isEmpty() && !node.hasExpiry();
    }

    private static Map<String, Object> describe(User user) {
        Map<String, Object> m = new LinkedHashMap<>();
        m.put("uuid", user.getUniqueId().toString());
        if (user.getUsername() != null) m.put("name", user.getUsername());
        m.put("primary_group", user.getPrimaryGroup());
        m.put("groups", user.getNodes(NodeType.INHERITANCE).stream().filter(LuckPermsRanks::managed).map(InheritanceNode::getGroupName).distinct().sorted().toList());
        return m;
    }

    @Override public Map<String, Object> player(UUID uuid) throws Exception {
        return describe(await(luckPerms.getUserManager().loadUser(uuid)));
    }

    @Override public Map<String, Object> change(UUID uuid, String name, String group, String action, List<String> within) throws Exception {
        if (await(luckPerms.getGroupManager().loadGroup(group)).isEmpty())
            throw new Refused(422, "group " + group + " does not exist in LuckPerms");
        if (name != null) await(luckPerms.getUserManager().savePlayerData(uuid, name));
        InheritanceNode node = InheritanceNode.builder(group).build();
        await(luckPerms.getUserManager().modifyUser(uuid, user -> {
            switch (action) {
                case "set" -> {
                    // A scoped set also drops "default": a player given a real rank is no longer "no rank".
                    user.data().clear(NodeType.INHERITANCE.predicate(n -> managed(n) && (within.isEmpty() || within.contains(n.getGroupName()) || n.getGroupName().equals("default"))));
                    user.data().add(node);
                    user.setPrimaryGroup(group);
                }
                case "add" -> user.data().add(node);
                case "remove" -> user.data().remove(node);
                default -> throw new Refused(400, "action must be set, add or remove");
            }
        }));
        Map<String, Object> out = player(uuid);
        out.put("op", action);
        out.put("group", group);
        return out;
    }
}
