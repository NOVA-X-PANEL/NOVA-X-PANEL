#!/usr/bin/env php
<?php
// Mirza Bot Helper CLI for NOVA-X-PANEL Integration
declare(strict_types=1);

$botDir = '/var/www/mirzabot';
$configPath = $botDir . '/config.php';
$tableScript = $botDir . '/table.php';
$pollScript = $botDir . '/poll.php';
$pollerService = 'mirzabot-poller.service';

function ensureNovabotWebService(): void {
    $unitPath = '/etc/systemd/system/novabot-web.service';
    if (!is_file($unitPath)) {
        $phpBin = '/usr/bin/php';
        if (!is_executable($phpBin)) {
            $found = trim((string)@shell_exec('command -v php 2>/dev/null'));
            if (!empty($found)) $phpBin = $found;
        }
        $unit = "[Unit]\nDescription=NOVA Bot Web Service (Local)\nAfter=network.target mariadb.service mysql.service\n\n[Service]\nType=simple\nUser=www-data\nGroup=www-data\nWorkingDirectory=/var/www/mirzabot\nEnvironment=\"PHP_CLI_SERVER_WORKERS=8\"\nExecStart={$phpBin} -d memory_limit=256M -d max_execution_time=60 -S 127.0.0.1:9099 -t /var/www/mirzabot\nRestart=always\nRestartSec=2\nStandardOutput=journal\nStandardError=journal\n\n[Install]\nWantedBy=multi-user.target\n";
        @file_put_contents($unitPath, $unit);
        @chmod($unitPath, 0644);
        @shell_exec('systemctl daemon-reload 2>&1');
    }
}

function loadBotConfig(string $path): array {
    if (!is_file($path)) return [];
    $content = (string)file_get_contents($path);
    $res = [];
    if (preg_match('/\$APIKEY\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['APIKEY'] = $m[1];
    if (preg_match('/\$adminnumber\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['adminnumber'] = $m[1];
    if (preg_match('/\$usernamebot\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['usernamebot'] = $m[1];
    if (preg_match('/\$domainhosts\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['domainhosts'] = $m[1];
    if (preg_match('/\$dbhost\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['dbhost'] = $m[1];
    if (preg_match('/\$dbname\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['dbname'] = $m[1];
    if (preg_match('/\$usernamedb\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['usernamedb'] = $m[1];
    if (preg_match('/\$passworddb\s*=\s*[\'"]([^\'"]*)[\'"];/', $content, $m)) $res['passworddb'] = $m[1];
    return $res;
}

function getDb(): ?PDO {
    global $configPath, $pdo;
    if ($pdo instanceof PDO) return $pdo;
    $cfg = loadBotConfig($configPath);
    $dbhost = $cfg['dbhost'] ?? '127.0.0.1';
    $dbname = $cfg['dbname'] ?? 'mirzabot';
    $usernamedb = $cfg['usernamedb'] ?? 'mirzauser';
    $passworddb = $cfg['passworddb'] ?? 'MirzaDbSecure_Nova!';
    try {
        $dsn = "mysql:host={$dbhost};dbname={$dbname};charset=utf8mb4";
        $pdo = new PDO($dsn, $usernamedb, $passworddb, [
            PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION,
            PDO::ATTR_DEFAULT_FETCH_MODE => PDO::FETCH_ASSOC,
        ]);
        return $pdo;
    } catch (\Throwable $e) {
        try {
            $pdo = new PDO("mysql:host=localhost;dbname={$dbname};charset=utf8mb4", $usernamedb, $passworddb, [
                PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION,
                PDO::ATTR_DEFAULT_FETCH_MODE => PDO::FETCH_ASSOC,
            ]);
            return $pdo;
        } catch (\Throwable $e2) {
            error_log("getDb error: " . $e2->getMessage());
            return null;
        }
    }
}

$cmd = $argv[1] ?? 'status';

if ($cmd === 'status') {
    $cfg = loadBotConfig($configPath);
    $token = $cfg['APIKEY'] ?? '';
    $adminId = $cfg['adminnumber'] ?? '';
    $username = $cfg['usernamebot'] ?? '';
    $domain = $cfg['domainhosts'] ?? '';

    $installed = !empty($token) && $token !== '{API_KEY}';
    $running = false;
    $botStatus = '';
    $users = 0;
    $orders = 0;

    if ($installed) {
        $pollerActive = (trim((string)@shell_exec('systemctl is-active mirzabot-poller.service 2>/dev/null')) === 'active');
        $running = $pollerActive;

        $db = getDb();
        if ($db) {
            try {
                $statusRow = $db->query("SELECT Bot_Status FROM setting LIMIT 1")->fetch(PDO::FETCH_ASSOC);
                $botStatus = (string)($statusRow['Bot_Status'] ?? '');
                if ($botStatus === 'botstatusoff') {
                    $running = false;
                }
                $users = (int) $db->query("SELECT COUNT(*) FROM user")->fetchColumn();
                $orders = (int) $db->query("SELECT COUNT(*) FROM invoice WHERE status = 'paid'")->fetchColumn();
            } catch (\Throwable $e) {}
        }
    }

    echo json_encode([
        'installed' => $installed,
        'running' => $running,
        'bot_token' => $installed ? (string)$token : '',
        'admin_chat_id' => $installed ? (string)$adminId : '',
        'bot_username' => $installed ? (string)$username : '',
        'domain' => (string)$domain,
        'registered_users' => $users,
        'active_orders' => $orders,
        'bot_status' => $botStatus,
    ]);
    exit(0);
}

if ($cmd === 'install') {
    $token = trim($argv[2] ?? '');
    $adminId = trim($argv[3] ?? '');
    $username = trim($argv[4] ?? '');
    $domain = trim($argv[5] ?? '');

    if ($token === '' || $adminId === '') {
        echo json_encode(['success' => false, 'error' => 'token and admin_id are required']);
        exit(1);
    }

    if (!is_file($configPath)) {
        echo json_encode(['success' => false, 'error' => 'config.php not found']);
        exit(1);
    }

    // Update config.php content safely
    $content = file_get_contents($configPath);
    $content = preg_replace('/\\$APIKEY\\s*=\\s*[\'"][^\'"]*[\'"];/', "\$APIKEY = '$token';", $content);
    $content = preg_replace('/\\$adminnumber\\s*=\\s*[\'"][^\'"]*[\'"];/', "\$adminnumber = '$adminId';", $content);
    if ($username !== '') {
        $content = preg_replace('/\\$usernamebot\\s*=\\s*[\'"][^\'"]*[\'"];/', "\$usernamebot = '$username';", $content);
    }
    if ($domain !== '') {
        $cleanDomain = preg_replace('#^https?://#', '', rtrim($domain, '/'));
        $content = preg_replace('/\\$domainhosts\\s*=\\s*[\'"][^\'"]*[\'"];/', "\$domainhosts = '$cleanDomain';", $content);
    }
    file_put_contents($configPath, $content);

    // Update DB
    $db = getDb();
    if ($db) {
        try {
            // Ensure product table has all required columns and safe defaults
            $db->exec("ALTER TABLE product ADD COLUMN IF NOT EXISTS limitip int(11) DEFAULT 0");
            $db->exec("ALTER TABLE product ADD COLUMN IF NOT EXISTS status_product varchar(20) DEFAULT NULL");
            $db->exec("ALTER TABLE product MODIFY one_buy_status varchar(20) DEFAULT '0'");
            $db->exec("ALTER TABLE product MODIFY hide_panel text DEFAULT NULL");
            $db->exec("ALTER TABLE product MODIFY limitip int(11) DEFAULT 0");

            // Check if admin already exists with an existing password hash, otherwise default to admin1234
            $existingAdmin = null;
            try {
                $stmtExist = $db->query("SELECT password FROM admin WHERE username = 'admin' LIMIT 1");
                if ($stmtExist) $existingAdmin = $stmtExist->fetch(PDO::FETCH_ASSOC);
            } catch (\Throwable $e) {}

            $hashedPass = (!empty($existingAdmin['password']) && str_starts_with($existingAdmin['password'], '$2'))
                ? $existingAdmin['password']
                : password_hash('admin1234', PASSWORD_BCRYPT, ['cost' => 12]);

            // Ensure the configured admin exists with administrator role without deleting others
            $stmt = $db->prepare("INSERT INTO admin (id_admin, username, password, rule) VALUES (?, 'admin', ?, 'administrator') ON DUPLICATE KEY UPDATE rule = 'administrator'");
            $stmt->execute([$adminId, $hashedPass]);

            // Ensure admin exists in user table with Active status
            $stmtUser = $db->prepare("INSERT INTO user (id, step, limit_usertest, roll_Status, Processing_value, Processing_value_one, Processing_value_tow, Processing_value_four, User_Status, number, Balance, pagenumber, username, agent, message_count, last_message_time, affiliates, affiliatescount, cardpayment, number_username, namecustom, register, verify, codeInvitation, pricediscount, maxbuyagent, joinchannel, score, status_cron) VALUES (?, 'none', '0', 0, '', '', '', '', 'Active', 'none', '0', '1', 'admin', 'f', '0', '0', '0', '0', '0', '100', 'none', UNIX_TIMESTAMP(), 1, SUBSTRING(MD5(RAND()), 1, 12), '0', '0', '0', '0', '1') ON DUPLICATE KEY UPDATE User_Status = 'Active'");
            $stmtUser->execute([$adminId]);

            $db->exec("UPDATE setting SET Bot_Status = 'botstatuson', roll_Status = 'rolleoff'");
            $db->prepare("UPDATE setting SET id_support = ?")->execute([$adminId]);
            $db->exec("UPDATE setting SET Channel_Report = '' WHERE Channel_Report LIKE '-%'");
            $db->exec("UPDATE topicid SET idreport = '0'");
        } catch (\Throwable $e) {
            error_log("mirzabot_helper install DB error: " . $e->getMessage());
        }
    }

    // Set Telegram webhook or restart poller
    if (is_file($tableScript)) {
        @shell_exec('php ' . escapeshellarg($tableScript) . ' 2>&1');
    }
    ensureNovabotWebService();
    @shell_exec('systemctl daemon-reload 2>&1');
    @shell_exec('systemctl enable --now mirzabot-poller.service 2>&1');
    @shell_exec('systemctl restart mirzabot-poller.service 2>&1');
    @shell_exec('systemctl enable --now novabot-web.service 2>&1');
    @shell_exec('systemctl restart novabot-web.service 2>&1');

    // Send proactive initial setup prompt to admin via Telegram
    if (!empty($token) && !empty($adminId)) {
        try {
            $topicRights = [
                'can_manage_chat' => true,
                'can_manage_topics' => true,
                'can_pin_messages' => true,
            ];
            $selectGroupKeyboard = json_encode([
                'keyboard' => [
                    [['text' => 'انتخاب گروه گزارشات', 'request_chat' => [
                        'request_id' => 1,
                        'chat_is_channel' => false,
                        'chat_is_forum' => true,
                        'user_administrator_rights' => $topicRights,
                        'bot_administrator_rights' => $topicRights,
                    ]]],
                    [['text' => 'بازگشت']]
                ],
                'resize_keyboard' => true,
            ]);
            $installNotice = "🎉 <b>ربات تلگرام شاپ شما با موفقیت نصب شد!</b>\n\n" .
                "⚠️ <b>مرحله الزامی راه‌اندازی:</b>\n" .
                "برای فعال‌سازی و شروع به کار ربات، حتماً باید آن را به یک <b>سوپرگروه دارای تاپیک (Topics)</b> اضافه کرده و به آن دسترسی کامل ادمین بدهید.\n\n" .
                "🔹 <b>روش اول:</b> دکمه «انتخاب گروه گزارشات» زیر را بزنید و گروه تاپیک‌دار خود را انتخاب نمایید.\n\n" .
                "🔹 <b>روش دوم:</b> ربات را مستقیماً به سوپرگروه تاپیک‌دار خود اضافه کرده و ادمین نمایید (ربات خودکار متصل و فعال می‌شود).\n\n" .
                "🔹 <b>روش سوم:</b> آیدی عددی گروه خود را (مانند <code>-100...</code>) به صورت پیام متنی ارسال فرمایید.";
            $ch = curl_init("https://api.telegram.org/bot{$token}/sendMessage");
            curl_setopt($ch, CURLOPT_RETURNTRANSFER, true);
            curl_setopt($ch, CURLOPT_SSL_VERIFYPEER, false);
            curl_setopt($ch, CURLOPT_SSL_VERIFYHOST, false);
            curl_setopt($ch, CURLOPT_TIMEOUT, 10);
            curl_setopt($ch, CURLOPT_POSTFIELDS, [
                'chat_id' => $adminId,
                'text' => $installNotice,
                'parse_mode' => 'HTML',
                'reply_markup' => $selectGroupKeyboard
            ]);
            curl_exec($ch);
            curl_close($ch);
        } catch (\Throwable $ignored) {}
    }

    echo json_encode(['success' => true]);
    exit(0);
}

if ($cmd === 'action') {
    $action = trim($argv[2] ?? '');
    $db = getDb();

    if ($action === 'start') {
        if ($db) {
            try {
                $db->exec("UPDATE setting SET Bot_Status = 'botstatuson'");
            } catch (\Throwable $e) {}
        }
        ensureNovabotWebService();
        @shell_exec('systemctl daemon-reload 2>&1');
        @shell_exec('systemctl enable --now mirzabot-poller.service 2>&1');
        @shell_exec('systemctl restart mirzabot-poller.service 2>&1');
        @shell_exec('systemctl enable --now novabot-web.service 2>&1');
        @shell_exec('systemctl restart novabot-web.service 2>&1');
        echo json_encode(['success' => true]);
        exit(0);
    }

    if ($action === 'stop') {
        if ($db) $db->exec("UPDATE setting SET Bot_Status = 'botstatusoff'");
        @shell_exec('systemctl stop mirzabot-poller.service 2>&1');
        @shell_exec('systemctl stop novabot-web.service 2>&1');
        echo json_encode(['success' => true]);
        exit(0);
    }

    if ($action === 'restart') {
        if (is_file($tableScript)) @shell_exec('php ' . escapeshellarg($tableScript) . ' 2>&1');
        ensureNovabotWebService();
        @shell_exec('systemctl daemon-reload 2>&1');
        @shell_exec('systemctl enable --now mirzabot-poller.service 2>&1');
        @shell_exec('systemctl restart mirzabot-poller.service 2>&1');
        @shell_exec('systemctl enable --now novabot-web.service 2>&1');
        @shell_exec('systemctl restart novabot-web.service 2>&1');
        echo json_encode(['success' => true]);
        exit(0);
    }

    if ($action === 'uninstall') {
        @shell_exec('systemctl stop mirzabot-poller.service 2>&1');
        @shell_exec('systemctl disable mirzabot-poller.service 2>&1');
        @shell_exec('systemctl stop novabot-web.service 2>&1');
        @shell_exec('systemctl disable novabot-web.service 2>&1');
        require_once $configPath;
        global $APIKEY;
        if (!empty($APIKEY) && $APIKEY !== '{API_KEY}') {
            @file_get_contents("https://api.telegram.org/bot{$APIKEY}/deleteWebhook?drop_pending_updates=true");
        }
        $content = file_get_contents($configPath);
        $content = preg_replace('/\\$APIKEY\\s*=\\s*[\'"][^\'"]*[\'"];/', "\$APIKEY = '{API_KEY}';", $content);
        $content = preg_replace('/\\$adminnumber\\s*=\\s*[\'"][^\'"]*[\'"];/', "\$adminnumber = '{admin_number}';", $content);
        file_put_contents($configPath, $content);
        if ($db) $db->exec("UPDATE setting SET Bot_Status = 'botstatusoff'");
        echo json_encode(['success' => true]);
        exit(0);
    }

    echo json_encode(['success' => false, 'error' => 'unknown action']);
    exit(1);
}

if ($cmd === 'restore') {
    $filePath = trim($argv[2] ?? '');
    if (empty($filePath) || !is_file($filePath)) {
        fwrite(STDERR, "Backup file not found: {$filePath}\n");
        echo json_encode(['success' => false, 'error' => 'Backup file not found']);
        exit(1);
    }
    $cfg = loadBotConfig($configPath);
    $dbhost = $cfg['dbhost'] ?? 'localhost';
    $dbname = $cfg['dbname'] ?? 'mirzabot';
    $usernamedb = $cfg['usernamedb'] ?? 'mirzauser';
    $passworddb = $cfg['passworddb'] ?? 'MirzaDbSecure_Nova!';

    $lower = strtolower($filePath);
    if (str_ends_with($lower, '.sql')) {
        $hostArg = ($dbhost === 'localhost' || empty($dbhost)) ? '' : ' -h ' . escapeshellarg($dbhost);
        $mysqlCmd = sprintf("mysql%s -u %s -p%s %s < %s 2>&1",
            $hostArg,
            escapeshellarg($usernamedb),
            escapeshellarg($passworddb),
            escapeshellarg($dbname),
            escapeshellarg($filePath)
        );
        exec($mysqlCmd, $out, $ret);
        if ($ret !== 0) {
            $err = implode("\n", $out);
            fwrite(STDERR, "Restore failed: {$err}\n");
            echo json_encode(['success' => false, 'error' => "Database restore failed: {$err}"]);
            exit(1);
        }
        if (is_file($tableScript)) @shell_exec('php ' . escapeshellarg($tableScript) . ' 2>&1');
        @shell_exec('systemctl restart mirzabot-poller.service 2>&1');
        echo json_encode(['success' => true, 'message' => 'Database restored successfully']);
        exit(0);
    } elseif (str_ends_with($lower, '.tar.gz') || str_ends_with($lower, '.tgz')) {
        $tarCmd = sprintf("tar -xzf %s -C /var/www 2>&1", escapeshellarg($filePath));
        exec($tarCmd, $out, $ret);
        if ($ret !== 0) {
            $err = implode("\n", $out);
            fwrite(STDERR, "Extraction failed: {$err}\n");
            echo json_encode(['success' => false, 'error' => "Archive extraction failed: {$err}"]);
            exit(1);
        }
        @shell_exec('chown -R www-data:www-data /var/www/mirzabot 2>/dev/null || true');
        @shell_exec('systemctl restart mirzabot-poller.service novabot-web.service 2>&1');
        echo json_encode(['success' => true, 'message' => 'Files extracted successfully']);
        exit(0);
    } else {
        fwrite(STDERR, "Unsupported file format. Please upload .sql or .tar.gz\n");
        echo json_encode(['success' => false, 'error' => 'Unsupported file format']);
        exit(1);
    }
}

if ($cmd === 'backup') {
    $targetPath = trim($argv[2] ?? '');
    if (empty($targetPath)) {
        fwrite(STDERR, "Target backup path required\n");
        echo json_encode(['success' => false, 'error' => 'Target backup path required']);
        exit(1);
    }
    $cfg = loadBotConfig($configPath);
    $dbhost = $cfg['dbhost'] ?? 'localhost';
    $dbname = $cfg['dbname'] ?? 'mirzabot';
    $usernamedb = $cfg['usernamedb'] ?? 'mirzauser';
    $passworddb = $cfg['passworddb'] ?? 'MirzaDbSecure_Nova!';

    $hostArg = ($dbhost === 'localhost' || empty($dbhost)) ? '' : ' -h ' . escapeshellarg($dbhost);
    $dumpCmd = sprintf("mysqldump%s -u %s -p%s %s > %s 2>&1",
        $hostArg,
        escapeshellarg($usernamedb),
        escapeshellarg($passworddb),
        escapeshellarg($dbname),
        escapeshellarg($targetPath)
    );
    exec($dumpCmd, $out, $ret);
    if ($ret !== 0 || !is_file($targetPath) || filesize($targetPath) === 0) {
        $err = implode("\n", $out);
        fwrite(STDERR, "Backup failed: {$err}\n");
        echo json_encode(['success' => false, 'error' => "Database backup failed: {$err}"]);
        exit(1);
    }
    $sql = file_get_contents($targetPath);
    $sql = preg_replace('/-- Current Database: `[^`]+`/', '-- Current Database: `novabot`', $sql);
    $sql = preg_replace('/-- Host: [^\\s]+    Database: [^\\s]+/', '-- Host: localhost    Database: novabot', $sql);
    $sql = preg_replace('/CREATE DATABASE [^;]+;/', '', $sql);
    $sql = preg_replace('/USE `[^`]+`;/', '', $sql);
    file_put_contents($targetPath, $sql);
    echo json_encode(['success' => true, 'message' => 'Database backup created successfully', 'path' => $targetPath]);
    exit(0);
}
