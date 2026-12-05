<?php
/**
 * Plugin Name: WP-Plattform Staging
 * Description: Written by the hosting panel on staging copies only. No mail, no payments, no webhooks, no background jobs.
 */

defined( 'ABSPATH' ) || exit;

// Report success so that forms can be tested; nothing is sent.
add_filter( 'pre_wp_mail', '__return_true', PHP_INT_MAX );
add_filter( 'automatic_updater_disabled', '__return_true', PHP_INT_MAX );
add_filter( 'woocommerce_available_payment_gateways', '__return_empty_array', PHP_INT_MAX );
add_filter( 'woocommerce_webhook_should_deliver', '__return_false', PHP_INT_MAX );
add_filter( 'action_scheduler_queue_runner_concurrent_batches', '__return_zero', PHP_INT_MAX );
add_filter( 'action_scheduler_allow_async_request_runner', '__return_false', PHP_INT_MAX );
