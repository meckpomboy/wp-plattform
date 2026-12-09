<?php
/**
 * Plugin Name: FAQ-Bot
 * Description: Antwortet auf vorbereitete Fragen und verweist sonst an den Kundendienst. Kommt ohne KI und ohne externe Dienste aus. Wird vom Hosting-Panel ein- und ausgeschaltet.
 * Version: 1.1.0
 */

if (!defined('ABSPATH')) {
	exit;
}

const WPPFAQ_VERSION = '1.1.0';

function wppfaq_defaults() {
	return array(
		'enabled'      => 1,
		'name'         => 'Assistent',
		'avatar'       => '',
		'teaser'       => 'Haben Sie eine Frage? Ich helfe gern.',
		'label'        => 'Fragen?',
		'title'        => 'Häufige Fragen',
		'greeting'     => 'Hallo! Wählen Sie eine Frage oder tippen Sie ein Stichwort ein.',
		'contact_text' => 'Dazu habe ich nichts Passendes gefunden. Unser Kundendienst hilft Ihnen gern weiter.',
		'phone'        => '',
		'email'        => '',
		'url'          => '',
		'color'        => '#1d4ed8',
	);
}

function wppfaq_options() {
	$saved = get_option('wppfaq_options', array());
	return wp_parse_args(is_array($saved) ? $saved : array(), wppfaq_defaults());
}

function wppfaq_sanitize($in) {
	$in    = is_array($in) ? $in : array();
	$d     = wppfaq_defaults();
	$color = sanitize_hex_color(isset($in['color']) ? $in['color'] : '');
	$text  = function ($key) use ($in, $d) {
		$value = isset($in[$key]) ? sanitize_text_field($in[$key]) : '';
		return '' === $value ? $d[$key] : $value;
	};
	return array(
		'enabled'      => empty($in['enabled']) ? 0 : 1,
		'name'         => $text('name'),
		'avatar'       => esc_url_raw(isset($in['avatar']) ? $in['avatar'] : '', array('http', 'https')),
		'teaser'       => isset($in['teaser']) ? sanitize_text_field($in['teaser']) : '',
		'label'        => $text('label'),
		'title'        => $text('title'),
		'greeting'     => $text('greeting'),
		'contact_text' => $text('contact_text'),
		'phone'        => preg_replace('/[^0-9+()\/ .-]/', '', isset($in['phone']) ? (string) $in['phone'] : ''),
		'email'        => sanitize_email(isset($in['email']) ? $in['email'] : ''),
		'url'          => esc_url_raw(isset($in['url']) ? $in['url'] : '', array('http', 'https')),
		'color'        => $color ? $color : $d['color'],
	);
}

add_action('init', function () {
	register_post_type('wpp_faq', array(
		'labels'              => array(
			'name'          => 'FAQ-Bot',
			'singular_name' => 'Frage',
			'menu_name'     => 'FAQ-Bot',
			'all_items'     => 'Alle Fragen',
			'add_new'       => 'Frage hinzufügen',
			'add_new_item'  => 'Neue Frage',
			'edit_item'     => 'Frage bearbeiten',
			'search_items'  => 'Fragen suchen',
			'not_found'     => 'Keine Fragen gefunden.',
		),
		'public'              => false,
		'show_ui'             => true,
		'show_in_menu'        => true,
		'show_in_rest'        => false,
		'exclude_from_search' => true,
		'has_archive'         => false,
		'rewrite'             => false,
		'menu_icon'           => 'dashicons-format-chat',
		'menu_position'       => 58,
		'supports'            => array('title', 'page-attributes'),
		'capability_type'     => 'post',
	));
	wppfaq_seed();
});

/** Example questions, saved as drafts: nothing appears on the site before somebody has read and published them. */
function wppfaq_seed() {
	if (get_option('wppfaq_seeded')) {
		return;
	}
	update_option('wppfaq_seeded', 1, false);
	$existing = wp_count_posts('wpp_faq');
	if ((int) $existing->publish + (int) $existing->draft + (int) $existing->pending > 0) {
		return;
	}
	$examples = array(
		array('Wie lange dauert die Lieferung?', 'Beispieltext, bitte anpassen: Die Lieferzeit steht bei jedem Produkt.', 'Lieferung, Lieferzeit, Versand, Paket, Dauer'),
		array('Was kostet der Versand?', 'Beispieltext, bitte anpassen: Die Versandkosten sehen Sie im Warenkorb, bevor Sie bestellen.', 'Versandkosten, Porto, Kosten, Versand'),
		array('Welche Zahlungsarten gibt es?', 'Beispieltext, bitte anpassen: Sie können die Zahlungsarten an der Kasse auswählen.', 'Zahlung, Zahlungsarten, bezahlen, PayPal, Rechnung, Karte'),
		array('Kann ich Ware zurückgeben?', 'Beispieltext, bitte anpassen: Bitte beachten Sie unsere Widerrufsbelehrung.', 'Rückgabe, Retoure, Widerruf, zurücksenden, umtauschen'),
		array('Wie erreiche ich den Kundendienst?', 'Beispieltext, bitte anpassen: Telefon und E-Mail stehen auf der Kontaktseite.', 'Kontakt, Kundendienst, Telefon, Mail, Öffnungszeiten, erreichen'),
	);
	foreach ($examples as $i => $e) {
		wp_insert_post(array(
			'post_type'   => 'wpp_faq',
			'post_status' => 'draft',
			'post_title'  => $e[0],
			'menu_order'  => $i,
			'meta_input'  => array('_wppfaq_answer' => $e[1], '_wppfaq_keywords' => $e[2]),
		));
	}
}

add_action('add_meta_boxes_wpp_faq', function () {
	add_meta_box('wppfaq_fields', 'Antwort und Stichwörter', 'wppfaq_fields_box', 'wpp_faq', 'normal', 'high');
});

function wppfaq_fields_box($post) {
	wp_nonce_field('wppfaq_save', 'wppfaq_nonce');
	$answer   = get_post_meta($post->ID, '_wppfaq_answer', true);
	$keywords = get_post_meta($post->ID, '_wppfaq_keywords', true);
	echo '<p><label for="wppfaq_answer"><strong>Antwort</strong></label></p>';
	echo '<textarea id="wppfaq_answer" name="wppfaq_answer" rows="6" class="widefat">' . esc_textarea($answer) . '</textarea>';
	echo '<p class="description">Nur Text. Web-Adressen mit https:// werden im Bot zu Links.</p>';
	echo '<p><label for="wppfaq_keywords"><strong>Stichwörter</strong></label></p>';
	echo '<input type="text" id="wppfaq_keywords" name="wppfaq_keywords" class="widefat" value="' . esc_attr($keywords) . '">';
	echo '<p class="description">Wörter, mit denen Besucher diese Frage suchen könnten, durch Komma getrennt.</p>';
	echo '<p class="description">Die Reihenfolge der Fragen im Bot legen Sie rechts unter „Reihenfolge“ fest. Die Frage selbst steht oben im Titelfeld.</p>';
}

add_action('save_post_wpp_faq', function ($post_id) {
	if (!isset($_POST['wppfaq_nonce']) || !wp_verify_nonce(sanitize_text_field(wp_unslash($_POST['wppfaq_nonce'])), 'wppfaq_save')) {
		return;
	}
	if (defined('DOING_AUTOSAVE') && DOING_AUTOSAVE) {
		return;
	}
	if (!current_user_can('edit_post', $post_id)) {
		return;
	}
	if (isset($_POST['wppfaq_answer'])) {
		update_post_meta($post_id, '_wppfaq_answer', sanitize_textarea_field(wp_unslash($_POST['wppfaq_answer'])));
	}
	if (isset($_POST['wppfaq_keywords'])) {
		update_post_meta($post_id, '_wppfaq_keywords', sanitize_text_field(wp_unslash($_POST['wppfaq_keywords'])));
	}
});

add_action('admin_menu', function () {
	add_submenu_page('edit.php?post_type=wpp_faq', 'FAQ-Bot: Einstellungen', 'Einstellungen', 'manage_options', 'wppfaq-settings', 'wppfaq_settings_page');
});

add_action('admin_init', function () {
	register_setting('wppfaq', 'wppfaq_options', array(
		'type'              => 'array',
		'sanitize_callback' => 'wppfaq_sanitize',
		'default'           => wppfaq_defaults(),
	));
});

add_action('admin_notices', function () {
	$screen = function_exists('get_current_screen') ? get_current_screen() : null;
	if (!$screen || 'edit-wpp_faq' !== $screen->id || wppfaq_items()) {
		return;
	}
	echo '<div class="notice notice-info"><p>Der Bot erscheint auf der Website, sobald mindestens eine Frage mit Antwort <strong>veröffentlicht</strong> ist. Die Beispielfragen sind Entwürfe: erst anpassen, dann veröffentlichen.</p></div>';
});

function wppfaq_field($label, $key, $o, $hint = '', $type = 'text') {
	$id = 'wppfaq_' . $key;
	echo '<tr><th scope="row"><label for="' . esc_attr($id) . '">' . esc_html($label) . '</label></th><td>';
	echo '<input class="regular-text" type="' . esc_attr($type) . '" id="' . esc_attr($id) . '" name="wppfaq_options[' . esc_attr($key) . ']" value="' . esc_attr($o[$key]) . '">';
	if ($hint) {
		echo '<p class="description">' . esc_html($hint) . '</p>';
	}
	echo '</td></tr>';
}

function wppfaq_area($label, $key, $o) {
	$id = 'wppfaq_' . $key;
	echo '<tr><th scope="row"><label for="' . esc_attr($id) . '">' . esc_html($label) . '</label></th><td>';
	echo '<textarea class="large-text" rows="3" id="' . esc_attr($id) . '" name="wppfaq_options[' . esc_attr($key) . ']">' . esc_textarea($o[$key]) . '</textarea>';
	echo '</td></tr>';
}

function wppfaq_settings_page() {
	if (!current_user_can('manage_options')) {
		return;
	}
	$o = wppfaq_options();
	echo '<div class="wrap"><h1>FAQ-Bot: Einstellungen</h1>';
	echo '<form method="post" action="options.php">';
	settings_fields('wppfaq');
	echo '<table class="form-table" role="presentation">';
	echo '<tr><th scope="row">Bot anzeigen</th><td><label><input type="checkbox" name="wppfaq_options[enabled]" value="1"' . checked(!empty($o['enabled']), true, false) . '> Auf der Website einblenden</label></td></tr>';
	wppfaq_field('Name des Assistenten', 'name', $o, 'Steht im Kopf des Fensters und in der Sprechblase, z. B. „Lena“ oder „Steini“.');
	wppfaq_field('Bild des Assistenten', 'avatar', $o, 'Adresse eines Bildes aus der Mediathek (quadratisch, ab 120 Pixel). Leer lassen für das kleine Gesicht.', 'url');
	wppfaq_field('Sprechblase', 'teaser', $o, 'Erscheint einmal pro Seitenaufruf nach wenigen Sekunden neben dem Knopf. Leer lassen, um sie auszuschalten.');
	wppfaq_field('Text des Knopfs', 'label', $o);
	wppfaq_field('Überschrift', 'title', $o);
	wppfaq_area('Begrüßung', 'greeting', $o);
	wppfaq_area('Text, wenn nichts passt', 'contact_text', $o);
	wppfaq_field('Telefon Kundendienst', 'phone', $o, 'Wird im Bot als Anruf-Link angezeigt.');
	wppfaq_field('E-Mail Kundendienst', 'email', $o, '', 'email');
	wppfaq_field('Kontaktseite', 'url', $o, 'Adresse mit https://, z. B. Ihr Kontaktformular.', 'url');
	wppfaq_field('Farbe', 'color', $o, 'Farbe des Knopfs und der Eigenfragen. Die Schrift darauf wird automatisch hell oder dunkel.', 'color');
	echo '</table>';
	submit_button();
	echo '</form></div>';
}

/** Published questions with an answer, in the order set by the owner. */
function wppfaq_items() {
	static $items = null;
	if (null !== $items) {
		return $items;
	}
	$items = array();
	$posts = get_posts(array(
		'post_type'      => 'wpp_faq',
		'post_status'    => 'publish',
		'posts_per_page' => 100,
		'orderby'        => array('menu_order' => 'ASC', 'title' => 'ASC'),
		'no_found_rows'  => true,
	));
	foreach ($posts as $p) {
		$answer = trim((string) get_post_meta($p->ID, '_wppfaq_answer', true));
		if ('' === $answer) {
			continue;
		}
		$items[] = array(
			'q' => wp_specialchars_decode($p->post_title, ENT_QUOTES),
			'a' => $answer,
			'k' => (string) get_post_meta($p->ID, '_wppfaq_keywords', true),
		);
	}
	return $items;
}

add_action('wp_enqueue_scripts', function () {
	$o = wppfaq_options();
	if (empty($o['enabled']) || !wppfaq_items()) {
		return;
	}
	$base = WPMU_PLUGIN_URL . '/wpp-faq-bot/';
	wp_enqueue_style('wppfaq', $base . 'faq-bot.css', array(), WPPFAQ_VERSION);
	wp_enqueue_script('wppfaq', $base . 'faq-bot.js', array(), WPPFAQ_VERSION, array('in_footer' => true, 'strategy' => 'defer'));
});

/** The data is no script, so a strict Content-Security-Policy leaves it alone. */
add_action('wp_footer', function () {
	$o     = wppfaq_options();
	$items = wppfaq_items();
	if (empty($o['enabled']) || !$items) {
		return;
	}
	$data = array(
		'options' => array(
			'name'     => $o['name'],
			'avatar'   => $o['avatar'],
			'teaser'   => $o['teaser'],
			'label'    => $o['label'],
			'title'    => $o['title'],
			'greeting' => $o['greeting'],
			'contact'  => $o['contact_text'],
			'phone'    => $o['phone'],
			'email'    => $o['email'],
			'url'      => $o['url'],
			'color'    => $o['color'],
		),
		'items'   => $items,
	);
	echo '<script type="application/json" id="wppfaq-data">' . wp_json_encode($data, JSON_HEX_TAG | JSON_HEX_AMP | JSON_HEX_APOS | JSON_HEX_QUOT | JSON_UNESCAPED_UNICODE) . '</script>' . "\n";
});
