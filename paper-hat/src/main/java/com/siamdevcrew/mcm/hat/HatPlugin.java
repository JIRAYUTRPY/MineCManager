package com.siamdevcrew.mcm.hat;

import java.util.Map;
import net.kyori.adventure.text.Component;
import net.kyori.adventure.text.format.NamedTextColor;
import org.bukkit.GameMode;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.enchantments.Enchantment;
import org.bukkit.entity.Player;
import org.bukkit.inventory.ItemStack;
import org.bukkit.inventory.PlayerInventory;
import org.bukkit.plugin.java.JavaPlugin;

/**
 * /hat: wear the block in your main hand on your head, or take the hat off with an empty hand.
 * Cosmetic only. Items never disappear or multiply: a stack gives one block to the head and keeps the
 * rest; a replaced or removed hat goes to the inventory, or drops at the player's feet when it is full.
 */
public final class HatPlugin extends JavaPlugin {
    static final String PERMISSION = "minecmanager.hat";

    @Override public boolean onCommand(CommandSender sender, Command command, String label, String[] args) {
        if (!(sender instanceof Player player)) {
            sender.sendMessage(Component.text("คำสั่งนี้ใช้ได้เฉพาะผู้เล่นในเกม", NamedTextColor.RED));
            return true;
        }
        if (!player.hasPermission(PERMISSION)) {
            player.sendMessage(Component.text("คุณยังไม่มีสิทธิ์ใช้ /hat", NamedTextColor.RED));
            return true;
        }
        PlayerInventory inv = player.getInventory();
        ItemStack hand = inv.getItemInMainHand();
        ItemStack hat = inv.getHelmet();
        boolean holding = !empty(hand), wearing = !empty(hat);
        HatRules.Decision d = HatRules.decide(player.getGameMode() == GameMode.SPECTATOR, holding, holding && HatRules.wearable(hand.getType()),
            wearing, wearing && hat.containsEnchantment(Enchantment.BINDING_CURSE), player.getGameMode() == GameMode.CREATIVE);
        switch (d) {
            case SPECTATOR -> fail(player, "ใช้ /hat ในโหมด spectator ไม่ได้");
            case NOTHING_TO_REMOVE -> fail(player, "ถือบล็อกไว้ในมือแล้วพิมพ์ /hat เพื่อสวมบนหัว");
            case NOT_A_BLOCK -> fail(player, "สวมบนหัวได้เฉพาะบล็อก เช่น ดอกไม้ พรม แก้ว หรือหัวมอนสเตอร์ · ไอเทมนี้ใช้ไม่ได้");
            case BOUND -> fail(player, "หมวกที่สวมอยู่มีคำสาป Curse of Binding จึงถอดด้วย /hat ไม่ได้");
            case REMOVE -> {
                inv.setHelmet(null);
                boolean dropped = giveOrDrop(player, hat);
                ok(player, dropped ? "ถอดหมวกแล้ว · กระเป๋าเต็ม หมวกตกอยู่ที่เท้า" : "ถอดหมวกเก็บเข้ากระเป๋าแล้ว");
            }
            case WEAR -> {
                ItemStack head = hand.clone();
                head.setAmount(1);
                inv.setHelmet(head);
                boolean dropped = false;
                if (hand.getAmount() > 1) {
                    ItemStack rest = hand.clone();
                    rest.setAmount(hand.getAmount() - 1);
                    inv.setItemInMainHand(rest);
                    if (wearing) dropped = giveOrDrop(player, hat);
                } else {
                    // A single block swaps with the old hat, like taking off a helmet by hand.
                    inv.setItemInMainHand(wearing ? hat : null);
                }
                ok(player, dropped ? "สวมบล็อกบนหัวแล้ว · กระเป๋าเต็ม หมวกเดิมตกอยู่ที่เท้า" : "สวมบล็อกบนหัวแล้ว");
            }
        }
        return true;
    }

    private static boolean empty(ItemStack item) {
        return item == null || item.getType().isAir() || item.getAmount() <= 0;
    }

    /** Puts the item in the inventory; whatever does not fit drops at the player's feet. Returns whether any dropped. */
    private static boolean giveOrDrop(Player player, ItemStack item) {
        Map<Integer, ItemStack> left = player.getInventory().addItem(item);
        left.values().forEach(rest -> player.getWorld().dropItemNaturally(player.getLocation(), rest));
        return !left.isEmpty();
    }

    private static void fail(Player player, String text) {
        player.sendMessage(Component.text(text, NamedTextColor.RED));
    }

    private static void ok(Player player, String text) {
        player.sendMessage(Component.text(text, NamedTextColor.GREEN));
    }
}
